// Package ackserver serves the page a person acks signed reviews from with a passkey, and the passkey
// enrollment page.
package ackserver

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/tunedev/vouch/internal/core/review"
)

//go:embed page.html page.js
var assets embed.FS

var page = template.Must(template.New("page.html").Funcs(template.FuncMap{"ago": ago}).ParseFS(assets, "page.html"))

// maxBody bounds every posted body.
const maxBody = 64 << 10

// Item is a review waiting for an ack; Blocking counts its findings at or above the gate severity.
type Item struct {
	ID        string
	Repo      string
	Label     string
	Key       string
	StartedAt time.Time
	Blocking  int
}

// Deps are the server's steps. Challenge returns the statement bytes for review id, their SHA-256 and the
// active credential ids; Blocking counts a review's findings at or above its repo's gate severity; Ack
// signs the posted statement with the assertion; Enroll passes an enrollment body to the signer; RPID is
// the relying party's host, or "" before one is set up.
type Deps struct {
	Pending   func(ctx context.Context) ([]Item, error)
	Load      func(id string) (review.Review, error)
	Blocking  func(rv review.Review) int
	Challenge func(id string) (statement []byte, challenge []byte, creds []string, err error)
	Ack       func(ctx context.Context, id string, statement review.AckStatement, assertion json.RawMessage) error
	Enroll    func(ctx context.Context, body io.Reader) error
	Now       func() time.Time
	RPID      func() string
}

// New routes the ack and enrollment pages to d, for requests whose Host is a loopback name or the RP host.
func New(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", d.list)
	mux.HandleFunc("GET /review/{id}", d.review)
	mux.HandleFunc("POST /review/{id}/challenge", d.challenge)
	mux.HandleFunc("POST /review/{id}/ack", d.ack)
	mux.HandleFunc("GET /enroll", d.enrollPage)
	mux.HandleFunc("POST /enroll", d.enroll)
	mux.Handle("GET /page.js", http.FileServerFS(assets))
	return d.knownHost(mux)
}

// knownHost refuses a request whose Host, without its port, is not localhost, a loopback IP or the RP host,
// so a page on another name that resolves to this machine cannot read it.
func (d Deps) knownHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		ip := net.ParseIP(host)
		rp := d.RPID()
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) && (rp == "" || host != rp) {
			http.Error(w, "unknown host "+r.Host, http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Challenger builds a Challenge step: the json.Marshal encoding of review id's statement at now, its
// SHA-256, and the ids creds returns.
func Challenger(load func(id string) (review.Review, error), now func() time.Time, creds func() ([]string, error)) func(id string) ([]byte, []byte, []string, error) {
	return func(id string) ([]byte, []byte, []string, error) {
		rv, err := load(id)
		if err != nil {
			return nil, nil, nil, err
		}
		ids, err := creds()
		if err != nil {
			return nil, nil, nil, err
		}
		b, _ := json.Marshal(review.NewAckStatement(rv.Meta, now()))
		sum := sha256.Sum256(b)
		return b, sum[:], ids, nil
	}
}

type view struct {
	RPID     string
	Now      time.Time
	Ackable  []Item
	Blocked  []Item
	Review   *review.Review
	Blocking int
	Enroll   bool
	CredAlgs string
}

func (d Deps) render(w http.ResponseWriter, v view) {
	v.Now, v.RPID = d.Now(), d.RPID()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (d Deps) list(w http.ResponseWriter, r *http.Request) {
	items, err := d.Pending(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var v view
	for _, it := range items {
		if it.Blocking > 0 {
			v.Blocked = append(v.Blocked, it)
		} else {
			v.Ackable = append(v.Ackable, it)
		}
	}
	d.render(w, v)
}

func (d Deps) review(w http.ResponseWriter, r *http.Request) {
	rv, err := d.Load(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	d.render(w, view{Review: &rv, Blocking: d.Blocking(rv)})
}

type challengeResponse struct {
	Statement   json.RawMessage `json:"statement"`
	Challenge   string          `json:"challenge"`
	Credentials []string        `json:"credentials"`
}

func (d Deps) challenge(w http.ResponseWriter, r *http.Request) {
	st, ch, creds, err := d.Challenge(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(challengeResponse{Statement: st, Challenge: base64.RawURLEncoding.EncodeToString(ch), Credentials: creds})
}

type ackRequest struct {
	Statement review.AckStatement `json:"statement"`
	Assertion json.RawMessage     `json:"assertion"`
}

func (d Deps) ack(w http.ResponseWriter, r *http.Request) {
	var req ackRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "ack request: "+err.Error(), http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	if err := d.Ack(r.Context(), id, req.Statement, req.Assertion); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	io.WriteString(w, "acked review "+id+"\n")
}

func (d Deps) enrollPage(w http.ResponseWriter, r *http.Request) {
	algs, _ := json.Marshal(webauthn.CredentialParametersDefault())
	d.render(w, view{Enroll: true, CredAlgs: string(algs)})
}

func (d Deps) enroll(w http.ResponseWriter, r *http.Request) {
	if err := d.Enroll(r.Context(), http.MaxBytesReader(w, r.Body, maxBody)); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	io.WriteString(w, "passkey saved: press Enter in the terminal running vouch passkey add\n")
}

// ago is how long before now t was, to the minute.
func ago(now, t time.Time) string {
	return now.Sub(t).Truncate(time.Minute).String()
}
