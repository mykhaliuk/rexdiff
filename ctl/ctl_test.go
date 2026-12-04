package ctl_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mykhaliuk/rexdiff/ctl"
	"github.com/mykhaliuk/rexdiff/internal/xctx"
)

// sockDir returns a directory for sockets. t.TempDir is too long for a
// socket path on macOS.
func sockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// serve runs a fake rexdiff for root in block.
func serve(t *testing.T, dir, root, block string) string {
	t.Helper()
	name := ctl.SocketName(block, 1)
	ln, err := ctl.Listen(t.Context(), dir, name)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := xctx.WithCancel(t.Context(), "fake rexdiff")
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctl.Serve(ctx, ln, func(_ context.Context, req ctl.Request) ctl.Response {
			if req.Op != ctl.OpInfo {
				return ctl.Response{Error: "op " + req.Op}
			}
			return ctl.Response{Info: &ctl.Info{Root: root, Block: block}}
		})
	}()
	t.Cleanup(func() { cancel(nil); <-done })
	return filepath.Join(dir, name)
}

func TestCall(t *testing.T) {
	t.Parallel()
	path := serve(t, sockDir(t), "/r", "block:b1")
	resp, err := ctl.Call(t.Context(), path, ctl.Request{Op: ctl.OpInfo})
	if err != nil || resp.Info == nil || resp.Info.Root != "/r" {
		t.Fatalf("info = %+v, %v", resp, err)
	}
	resp, err = ctl.Call(t.Context(), path, ctl.Request{Op: "nope"})
	if err != nil || resp.Error != "op nope" {
		t.Fatalf("nope = %+v, %v", resp, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, %v", info.Mode(), err)
	}
}

func TestListen(t *testing.T) {
	t.Parallel()
	dir := sockDir(t)
	serve(t, dir, "/r", "block:b1")
	if _, err := ctl.Listen(t.Context(), dir, ctl.SocketName("block:b1", 1)); err == nil {
		t.Error("a second rexdiff can listen on a socket in use")
	}
	// A socket without a process, as after a crash.
	stale := filepath.Join(dir, "stale.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	ln, err = ctl.Listen(t.Context(), dir, "stale.sock")
	if err != nil {
		t.Fatalf("listen on a stale socket: %v", err)
	}
	_ = ln.Close()

	open := sockDir(t)
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ctl.Listen(t.Context(), open, "x.sock"); err == nil || !strings.Contains(err.Error(), "open to other users") {
		t.Errorf("listen in an open directory: %v", err)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()
	dir := sockDir(t)
	repo := t.TempDir()
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(repo); err == nil {
		repo = real
	}
	a := serve(t, dir, repo, "block:a")
	b := serve(t, dir, "/other", "block:b")

	if got, err := ctl.Find(t.Context(), dir, sub, ""); err != nil || got != a {
		t.Errorf("find by dir = %q, %v; want %q", got, err, a)
	}
	if got, err := ctl.Find(t.Context(), dir, sub, "b"); err != nil || got != b {
		t.Errorf("find by block = %q, %v; want %q", got, err, b)
	}
	if _, err := ctl.Find(t.Context(), dir, t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "only for") {
		t.Errorf("find elsewhere: %v", err)
	}
	serve(t, dir, repo, "block:c")
	if _, err := ctl.Find(t.Context(), dir, repo, ""); err == nil || !strings.Contains(err.Error(), "select one with -block") {
		t.Errorf("find with two: %v", err)
	}
}

func TestSocketName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		block string
		want  string
	}{
		{"block:01a2", "01a2.sock"},
		{"x", "x.sock"},
		{"", "pid-7.sock"},
	} {
		if got := ctl.SocketName(tc.block, 7); got != tc.want {
			t.Errorf("SocketName(%q) = %q, want %q", tc.block, got, tc.want)
		}
	}
}
