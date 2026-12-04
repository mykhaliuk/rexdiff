// Package ctl lets another process, such as a coding agent, read and
// change the review comments of a running rexdiff.
//
// Each rexdiff listens on a Unix socket in [Dir]. A client sends one JSON
// [Request] per connection and reads one JSON [Response]. The comments stay
// in the memory of rexdiff: they go away when rexdiff quits.
package ctl

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mykhaliuk/rexdiff/internal/proc"
	"github.com/mykhaliuk/rexdiff/internal/xctx"
)

// The operations of a [Request].
const (
	OpInfo = "info" // the state of rexdiff
	OpList = "list" // all comments
	OpAdd  = "add"  // a comment on the lines Start to End of Path
	OpEdit = "edit" // a new text or new lines for comment ID
	OpRm   = "rm"   // remove comment ID
	OpSend = "send" // paste the comments into an agent, as the send key does
)

// Sides of a comment.
const (
	SideNew = "new"
	SideOld = "old" // removed lines
)

// Request is one call. Fields that an operation does not use must be zero.
type Request struct {
	Op   string `json:"op"`
	ID   int    `json:"id,omitzero"`
	Path string `json:"path,omitzero"`
	Side string `json:"side,omitzero"` // "" means SideNew
	// Start and End are 1-based and inclusive. For OpEdit, 0 keeps the
	// lines.
	Start int `json:"start,omitzero"`
	End   int `json:"end,omitzero"`
	// Text is the comment. For OpEdit, "" keeps the text.
	Text string `json:"text,omitzero"`
	// To selects the agent of OpSend by block ID or name. "" means the
	// agent of the last send, or else the only agent in the repository.
	To string `json:"to,omitzero"`
}

// Response is the result of one call. Error is "" on success.
type Response struct {
	Error string `json:"error,omitzero"`
	// Retry is true if the call can succeed later, as when the changes
	// are still loading.
	Retry    bool      `json:"retry,omitzero"`
	Info     *Info     `json:"info,omitzero"`
	Comment  *Comment  `json:"comment,omitzero"`
	Comments []Comment `json:"comments,omitzero"`
	Sent     *Sent     `json:"sent,omitzero"`
}

// Info describes a running rexdiff.
type Info struct {
	Root  string `json:"root"`  // the repository
	Block string `json:"block"` // the Rex block of rexdiff, or ""
	PID   int    `json:"pid"`
	// Loaded is false until the changes are read. OpAdd fails until then.
	Loaded bool   `json:"loaded"`
	Scope  string `json:"scope"`
	// Rev names the compared commits. "" means the working tree.
	Rev      string   `json:"rev"`
	Files    []string `json:"files"` // the changed files, which OpAdd accepts
	Comments int      `json:"comments"`
}

// Comment is a review comment.
type Comment struct {
	ID       int    `json:"id"`
	Path     string `json:"path"`
	Side     string `json:"side"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Text     string `json:"text"`
	Location string `json:"location"` // as the review text shows it
	// Stale is true if the lines may no longer hold the commented code.
	Stale bool `json:"stale"`
	// InDiff is false for a comment on the Files tab.
	InDiff bool   `json:"in_diff"`
	Rev    string `json:"rev"`
}

// Sent is the result of OpSend.
type Sent struct {
	Agent    string `json:"agent"`
	Block    string `json:"block"`
	Comments int    `json:"comments"`
}

// Dir returns the directory of the sockets. REXDIFF_CTL_DIR overrides it.
// The default is short, because a socket path has at most 104 bytes on
// macOS, and TMPDIR there is long.
func Dir(env []string) string {
	if d := proc.Getenv(env, "REXDIFF_CTL_DIR"); d != "" {
		return d
	}
	return filepath.Join("/tmp", "rexdiff-"+strconv.Itoa(os.Getuid()))
}

// SocketName returns the file name of the socket for a rexdiff in block,
// or for process pid outside Rex.
func SocketName(block string, pid int) string {
	if id, ok := strings.CutPrefix(block, "block:"); ok && id != "" {
		return id + ".sock"
	}
	if block != "" {
		return block + ".sock"
	}
	return "pid-" + strconv.Itoa(pid) + ".sock"
}

// maxPath is the size of sun_path on macOS, less the final NUL.
const maxPath = 103

// Listen makes dir if needed and listens on the socket name in it. It
// removes a socket that no process listens on, as after a crash.
func Listen(ctx context.Context, dir, name string) (net.Listener, error) {
	if err := makeDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if len(path) > maxPath {
		return nil, fmt.Errorf("socket path too long: %s", path)
	}
	if _, err := os.Lstat(path); err == nil {
		if conn, err := dial(ctx, path); err == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("%s is in use", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// makeDir refuses a directory that other users can use, because a client
// trusts the sockets in it.
func makeDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	case ok && int(st.Uid) != os.Getuid():
		return fmt.Errorf("%s belongs to another user", dir)
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s is open to other users", dir)
	}
	return nil
}

// connTimeout limits one call. A send pastes into an agent, so it can
// take a few seconds.
const connTimeout = 30 * time.Second

// Serve answers requests on ln until ctx is done, and then closes ln. It
// calls handle for each request, from many goroutines at once.
func Serve(ctx context.Context, ln net.Listener, handle func(context.Context, Request) Response) {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() { _ = ln.Close() }()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				time.Sleep(100 * time.Millisecond) // for example, too many open files
				continue
			}
			return
		}
		go serveConn(ctx, conn, handle)
	}
}

func serveConn(ctx context.Context, conn net.Conn, handle func(context.Context, Request) Response) {
	defer func() { _ = conn.Close() }()
	ctx, cancel := xctx.WithTimeout(ctx, connTimeout, "ctl call")
	defer cancel(nil)
	_ = conn.SetDeadline(time.Now().Add(connTimeout))
	var req Request
	var resp Response
	if err := json.UnmarshalDecode(jsontext.NewDecoder(conn), &req, json.RejectUnknownMembers(true)); err != nil {
		resp.Error = "bad request: " + err.Error()
	} else {
		resp = handle(ctx, req)
	}
	_ = json.MarshalWrite(conn, resp)
}

// Call sends req to the socket at path.
func Call(ctx context.Context, path string, req Request) (Response, error) {
	conn, err := dial(ctx, path)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	if err := json.MarshalWrite(conn, req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.UnmarshalDecode(jsontext.NewDecoder(conn), &resp); err != nil {
		if ctx.Err() != nil {
			return Response{}, context.Cause(ctx)
		}
		return Response{}, fmt.Errorf("read the answer of %s: %w", path, err)
	}
	return resp, nil
}

func dial(ctx context.Context, path string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

const findTimeout = 2 * time.Second

// ErrNotFound means that no rexdiff matches. One can start soon.
var ErrNotFound = errors.New("no rexdiff runs")

// Find returns the socket of the rexdiff in block, if block is not "".
// Otherwise it returns the socket of the only rexdiff whose repository
// holds dir. It removes sockets that no process listens on.
func Find(ctx context.Context, sockets, dir, block string) (string, error) {
	paths, err := filepath.Glob(filepath.Join(sockets, "*.sock"))
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var found []string
	var roots []string
	for _, path := range paths {
		ctx, cancel := xctx.WithTimeout(ctx, findTimeout, "ctl info")
		resp, err := Call(ctx, path, Request{Op: OpInfo})
		cancel(nil)
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			_ = os.Remove(path) // left by a crash
			continue
		case err != nil || resp.Info == nil:
			continue
		}
		info := resp.Info
		if block != "" {
			if info.Block == block || info.Block == "block:"+block {
				return path, nil
			}
			continue
		}
		roots = append(roots, info.Root)
		if within(dir, info.Root) {
			found = append(found, path)
		}
	}
	switch {
	case block != "":
		return "", fmt.Errorf("%w in block %s", ErrNotFound, block)
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return "", fmt.Errorf("%d rexdiffs run for %s: select one with -block", len(found), dir)
	case len(roots) == 0:
		return "", ErrNotFound
	}
	slices.Sort(roots)
	return "", fmt.Errorf("%w for %s, only for: %s", ErrNotFound, dir, strings.Join(slices.Compact(roots), ", "))
}

func within(dir, root string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
