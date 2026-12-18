package ipc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func serve(t *testing.T, h Handler) string {
	t.Helper()
	// Unix socket paths are limited to about 100 bytes; t.TempDir can be longer.
	dir, err := os.MkdirTemp("/tmp", "pixy-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, SocketName)
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Serve(ctx, l, h, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return path
}

func echo(req Request) Response {
	if req.Cmd == CmdStatus {
		return Response{OK: true, Status: &Status{State: "parked", Camera: "idle"}}
	}
	return Response{OK: true}
}

func TestRoundTrip(t *testing.T) {
	path := serve(t, echo)
	resp, err := Call(path, Request{Cmd: CmdStatus})
	if err != nil || !resp.OK || resp.Status == nil || resp.Status.State != "parked" {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
	on := true
	resp, err = Call(path, Request{Cmd: CmdPrivacy, On: &on})
	if err != nil || !resp.OK {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

func TestSocketIsOwnerOnly(t *testing.T) {
	path := serve(t, echo)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket mode = %v, want 0600", perm)
	}
}

func raw(t *testing.T, path, payload string) string {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	// The service may answer and hang up before a long payload is fully
	// written, so a write error is not a test failure.
	_, _ = c.Write([]byte(payload))
	out, _ := io.ReadAll(c)
	return string(out)
}

func TestMalformedRequestsAreRejected(t *testing.T) {
	called := false
	path := serve(t, func(Request) Response { called = true; return Response{OK: true} })
	bad := map[string]string{
		"not json":      "park\n",
		"unknown field": `{"cmd":"status","raw":"0901"}` + "\n",
		"wrong type":    `{"cmd":5}` + "\n",
		"oversized":     `{"cmd":"` + strings.Repeat("a", 2*maxRequestBytes) + `"}` + "\n",
	}
	for name, payload := range bad {
		out := raw(t, path, payload)
		if name == "oversized" && out == "" {
			continue // connection dropped before the answer could be read: also a rejection
		}
		if !strings.Contains(out, `"ok":false`) || !strings.Contains(out, "bad request") {
			t.Errorf("%s: answer = %q", name, out)
		}
	}
	if called {
		t.Fatal("handler ran for a malformed request")
	}
}

func TestCallWithoutService(t *testing.T) {
	_, err := Call(filepath.Join(t.TempDir(), "none.sock"), Request{Cmd: CmdStatus})
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("err = %v, want ErrNotRunning", err)
	}
}

func TestSecondInstanceIsRefusedAndStaleSocketReplaced(t *testing.T) {
	path := serve(t, echo)
	if _, err := Listen(path); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("err = %v, want ErrAlreadyRunning", err)
	}

	dir, err := os.MkdirTemp("/tmp", "pixy-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	stale := filepath.Join(dir, SocketName)
	if err := os.WriteFile(stale, nil, 0o600); err != nil { // left by a crash
		t.Fatal(err)
	}
	l, err := Listen(stale)
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	l.Close()
}
