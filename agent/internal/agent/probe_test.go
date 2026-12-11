package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/config"
)

// ADR-0014, rule 1: any answer from Castmill counts as reaching it, a server
// error or a redirect whose target fails included; the players' "online"
// (no error) still needs a full answer.
func TestProbeAnswers(t *testing.T) {
	var status int
	var redirect string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	cfg := config.Defaults()
	cfg.Paths.RunDir = filepath.Join(t.TempDir(), "run")
	a := &Agent{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), backend: srv.URL,
		http: &http.Client{Timeout: 5 * time.Second}}
	ctx := context.Background()
	var answered *backendAnswerError

	status = http.StatusOK
	if err := a.probe(ctx); err != nil {
		t.Fatalf("200: %v", err)
	}
	status = http.StatusBadGateway
	if err := a.probe(ctx); !errors.As(err, &answered) {
		t.Fatalf("502 must count as an answer: %v", err)
	}
	redirect = "http://127.0.0.1:1/unreachable"
	if err := a.probe(ctx); !errors.As(err, &answered) {
		t.Fatalf("a redirect to somewhere unreachable must count as an answer: %v", err)
	}
	redirect = "http://127.0.0.1:1/%zz" // a Location Go can't parse
	if err := a.probe(ctx); !errors.As(err, &answered) {
		t.Fatalf("a redirect with a bad Location must count as an answer: %v", err)
	}
	srv.Close()
	if err := a.probe(ctx); err == nil || errors.As(err, &answered) {
		t.Fatalf("no server: %v", err)
	}
}
