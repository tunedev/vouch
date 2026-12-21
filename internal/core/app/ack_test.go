package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
)

func ackWith(mode review.Mode, signed *review.AckStatement) AckSteps {
	rv := review.Review{Meta: review.Meta{ID: "r1", Repo: review.RepoID{Host: "github.com", Owner: "acme", Name: "widget"},
		Key: "aaaaaaaaaaaa-bbbbbbbbbbbb", HeadTree: strings.Repeat("a", 40), BaseTree: strings.Repeat("b", 40)}}
	return AckSteps{
		Load:   func(string) (review.Review, error) { return rv, nil },
		Mode:   func(review.RepoID) review.Mode { return mode },
		Show:   func(review.Review) {},
		Ack:    func(string, time.Time) error { return nil },
		Sign:   func(_ context.Context, st review.AckStatement) error { *signed = st; return nil },
		Policy: func(review.RepoID) review.Policy { return review.Policy{GateSeverity: review.Blocker} },
		Now:    func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
}

func TestAckSignsThePostedStatementUnchanged(t *testing.T) {
	var got review.AckStatement
	s := ackWith(review.Signed, &got)
	rv, _ := s.Load("r1")
	posted := review.NewAckStatement(rv.Meta, time.Date(2026, 12, 21, 9, 30, 0, 123, time.UTC))
	if _, err := Ack(context.Background(), s, "", "r1", &posted); err != nil {
		t.Fatal(err)
	}
	if got != posted {
		t.Fatalf("signed %+v, want posted %+v", got, posted)
	}
}

func TestAckRefusesAPostedStatementForAnotherReview(t *testing.T) {
	var got review.AckStatement
	s := ackWith(review.Signed, &got)
	rv, _ := s.Load("r1")
	posted := review.NewAckStatement(rv.Meta, time.Now())
	posted.HeadTree = strings.Repeat("c", 40)
	if _, err := Ack(context.Background(), s, "", "r1", &posted); err == nil {
		t.Fatal("a statement for other code was signed")
	}
	if got != (review.AckStatement{}) {
		t.Fatalf("signer was called with %+v", got)
	}
}

func TestAckNamesAReEncodedStatement(t *testing.T) {
	var got review.AckStatement
	s := ackWith(review.Signed, &got)
	rv, _ := s.Load("r1")
	posted := review.NewAckStatement(rv.Meta, time.Now())
	posted.SignedAt = posted.SignedAt.In(time.FixedZone("", 3600))
	_, err := Ack(context.Background(), s, "", "r1", &posted)
	if err == nil || !strings.Contains(err.Error(), "re-encoded") || strings.Contains(err.Error(), "not for review") {
		t.Fatalf("err = %v", err)
	}
	if got != (review.AckStatement{}) {
		t.Fatalf("signer was called with %+v", got)
	}
}

func TestAckRefusesAPostedStatementInAStandardRepo(t *testing.T) {
	var got review.AckStatement
	s := ackWith(review.Standard, &got)
	rv, _ := s.Load("r1")
	posted := review.NewAckStatement(rv.Meta, time.Now())
	_, err := Ack(context.Background(), s, "", "r1", &posted)
	if err == nil || !strings.Contains(err.Error(), "passkey acks are for signed repos") {
		t.Fatalf("err = %v", err)
	}
}
