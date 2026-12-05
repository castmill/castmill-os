package playerlink

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Serve returns only once a call that was being answered has ended, and the
// player's connection is closed.
func TestServeWaitsForCalls(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "cm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	started := make(chan struct{})
	var ended atomic.Bool
	handler := func(ctx context.Context, _, _ string, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		ended.Store(true)
		return nil, ctx.Err()
	}
	path := filepath.Join(dir, "player.sock")
	s, err := Listen(path, handler, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { s.Serve(ctx); close(served) }()

	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintln(c, `{"type":"hello","output":"HDMI-A-1"}`)
	fmt.Fprintln(c, `{"type":"call","id":"1","method":"x"}`)
	<-started
	cancel()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't return")
	}
	if !ended.Load() {
		t.Error("Serve returned while a call was being answered")
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	for {
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Error("the connection wasn't closed")
			}
			break
		}
	}
}
