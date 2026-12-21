package ackserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/core/review"
)

var now = time.Date(2026, 12, 21, 10, 15, 0, 123456789, time.UTC)

var meta = review.Meta{ID: "2026-12-21T101500.000-local-feat-0cab559", Label: "feat",
	Repo: review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"},
	Key:  "aaaaaaaaaaaa-bbbbbbbbbbbb", HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}

func fakeDeps() Deps {
	return Deps{
		Pending: func(context.Context) ([]Item, error) { return nil, nil },
		Load: func(id string) (review.Review, error) {
			if id != meta.ID {
				return review.Review{}, errors.New("no such review")
			}
			return review.Review{Meta: meta}, nil
		},
		Ack:      func(context.Context, string, review.AckStatement, json.RawMessage) error { return nil },
		Enroll:   func(context.Context, io.Reader) error { return nil },
		Blocking: func(review.Review) int { return 0 },
		Now:      func() time.Time { return now },
		RPID:     func() string { return "pc.tail.ts.net" },
	}
}

func serve(t *testing.T, d Deps, method, path, body string) (int, string) {
	t.Helper()
	return serveHost(t, d, "127.0.0.1:8475", method, path, body)
}

func serveHost(t *testing.T, d Deps, host, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	rec := httptest.NewRecorder()
	New(d).ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestPendingListsAckableAndBlockedSeparately(t *testing.T) {
	d := fakeDeps()
	d.Pending = func(context.Context) ([]Item, error) {
		return []Item{
			{ID: "clean-review", Repo: "github.com/acme/widget", Label: "feat", StartedAt: now.Add(-time.Minute)},
			{ID: "blocked-review", Repo: "github.com/acme/widget", Label: "fix", StartedAt: now.Add(-time.Hour), Blocking: 2},
		}, nil
	}
	code, body := serve(t, d, "GET", "/", "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	ackable, blocked, ok := strings.Cut(body, "Fix before acking")
	if !ok {
		t.Fatalf("no blocked section:\n%s", body)
	}
	if !strings.Contains(ackable, `href="/review/clean-review"`) || strings.Contains(ackable, "blocked-review") {
		t.Fatalf("ackable section:\n%s", ackable)
	}
	if !strings.Contains(blocked, "blocked-review") || strings.Contains(blocked, ">Ack<") {
		t.Fatalf("a blocked review must be listed without an ack button:\n%s", blocked)
	}
	if !strings.Contains(ackable, ">Ack<") {
		t.Fatalf("a clean review needs an ack button:\n%s", ackable)
	}
}

func TestChallengeIsTheHashOfTheStatementBytes(t *testing.T) {
	d := fakeDeps()
	d.Challenge = Challenger(d.Load, d.Now, func() ([]string, error) { return []string{"cred-1"}, nil })
	code, body := serve(t, d, "POST", "/review/"+meta.ID+"/challenge", "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Statement   json.RawMessage `json:"statement"`
		Challenge   string          `json:"challenge"`
		Credentials []string        `json:"credentials"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(review.NewAckStatement(meta, now))
	if string(got.Statement) != string(want) {
		t.Fatalf("statement %s, want %s", got.Statement, want)
	}
	sum := sha256.Sum256(want)
	if got.Challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatalf("challenge %s is not the hash of the statement", got.Challenge)
	}
	if len(got.Credentials) != 1 || got.Credentials[0] != "cred-1" {
		t.Fatalf("credentials %v", got.Credentials)
	}
}

func TestAckShowsTheSignerError(t *testing.T) {
	d := fakeDeps()
	refusal := "no active passkey: run: sudo /usr/local/bin/vouch passkey add"
	var posted review.AckStatement
	d.Ack = func(_ context.Context, id string, st review.AckStatement, assertion json.RawMessage) error {
		posted = st
		return errors.New(refusal)
	}
	st := review.NewAckStatement(meta, now)
	b, _ := json.Marshal(map[string]any{"statement": st, "assertion": json.RawMessage(`{"id":"x"}`)})
	code, body := serve(t, d, "POST", "/review/"+meta.ID+"/ack", string(b))
	if code == 200 || !strings.Contains(body, refusal) {
		t.Fatalf("%d %s", code, body)
	}
	if posted != st {
		t.Fatalf("posted %+v, want %+v", posted, st)
	}
}

func TestReviewIDsThatAreNotReviewIDsLoadNothing(t *testing.T) {
	st := store.Store{Home: t.TempDir()}
	if _, err := st.Save(review.Review{Meta: meta, Result: review.Result{Verdict: "ok"}}); err != nil {
		t.Fatal(err)
	}
	d := fakeDeps()
	d.Load = st.Load
	if code, body := serve(t, d, "GET", "/review/"+meta.ID, ""); code != 200 {
		t.Fatalf("a real id: %d %s", code, body)
	}
	for _, path := range []string{"/review/%2A", "/review/..%2F..%2F..%2Ftmp%2Fx"} {
		if code, body := serve(t, d, "GET", path, ""); code != 404 || strings.Contains(body, meta.ID) {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
}

func TestOnlyLoopbackAndTheRPHostAreServed(t *testing.T) {
	d := fakeDeps()
	for _, host := range []string{"127.0.0.1:8475", "localhost:8475", "127.0.0.1", "pc.tail.ts.net"} {
		if code, body := serveHost(t, d, host, "GET", "/", ""); code != 200 {
			t.Fatalf("%s: %d %s", host, code, body)
		}
	}
	for _, host := range []string{"evil.example", "evil.example:8475"} {
		if code, _ := serveHost(t, d, host, "GET", "/", ""); code != 421 {
			t.Fatalf("%s: %d, want 421", host, code)
		}
	}
	d.RPID = func() string { return "" }
	if code, _ := serveHost(t, d, "pc.tail.ts.net", "GET", "/", ""); code != 421 {
		t.Fatalf("with no rp.json only loopback is served, got %d", code)
	}
}

func TestPageCarriesTheRPID(t *testing.T) {
	_, body := serve(t, fakeDeps(), "GET", "/enroll", "")
	if !strings.Contains(body, `data-rp-id="pc.tail.ts.net"`) {
		t.Fatalf("enroll page:\n%s", body)
	}
}

func TestABlockedReviewHasNoAckButton(t *testing.T) {
	d := fakeDeps()
	code, body := serve(t, d, "GET", "/review/"+meta.ID, "")
	if code != 200 || !strings.Contains(body, `id="ack"`) {
		t.Fatalf("a clean review needs an ack button: %d\n%s", code, body)
	}
	d.Blocking = func(review.Review) int { return 2 }
	code, body = serve(t, d, "GET", "/review/"+meta.ID, "")
	if code != 200 || strings.Contains(body, `id="ack"`) || !strings.Contains(body, "2 blocking finding(s): fix them before acking") {
		t.Fatalf("a blocked review must show no ack button: %d\n%s", code, body)
	}
}
