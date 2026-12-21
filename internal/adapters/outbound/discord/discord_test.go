package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostSendsContent(t *testing.T) {
	got := make(chan map[string]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := Post(context.Background(), srv.URL, "acme/widget review r1 acked with passkey ipad", time.Second); err != nil {
		t.Fatal(err)
	}
	if body := <-got; len(body) != 1 || body["content"] != "acme/widget review r1 acked with passkey ipad" {
		t.Fatalf("posted %v", body)
	}
}

func TestPostRefusesANon2xxAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := Post(context.Background(), srv.URL, "x", time.Second); err == nil {
		t.Fatal("a 500 answer was not an error")
	}
}

func TestPostTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)
	start := time.Now()
	err := Post(context.Background(), srv.URL, "x", 50*time.Millisecond)
	if err == nil {
		t.Fatal("a stalled webhook was not an error")
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("error %q names the webhook URL", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Post took %v with a 50ms timeout", took)
	}
}
