package test

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/mykhaliuk/rexdiff/internal/testgit"
)

// ctlDir returns a socket directory. t.TempDir is too long for a socket
// path on macOS.
func ctlDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rdc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type ctlResult struct {
	Comment *struct {
		ID         int
		Path, Side string
		Start, End int
		Text       string
		Location   string
	}
	Comments []struct {
		ID       int
		Text     string
		Location string
	}
	Info *struct {
		Root   string
		Block  string
		Loaded bool
		Files  []string
	}
	Sent *struct {
		Agent    string
		Comments int
	}
}

// ctlRun runs rexdiff ctl in repo. It returns the result, or the error
// text if the command fails.
func ctlRun(t *testing.T, repo, dir string, stdin string, args ...string) (ctlResult, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary(t), append([]string{"ctl"}, args...)...)
	cmd.Dir = repo
	cmd.Env = append(cleanEnv(), "REXDIFF_CTL_DIR="+dir)
	cmd.Env = append(cmd.Env, testgit.ToolEnv(t)...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return ctlResult{}, strings.TrimSpace(stderr.String())
	}
	var r ctlResult
	if err := json.Unmarshal(out, &r, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatalf("ctl %q: %v\n%s", args, err, out)
	}
	return r, ""
}

func ctlOK(t *testing.T, repo, dir string, args ...string) ctlResult {
	t.Helper()
	r, errText := ctlRun(t, repo, dir, "", args...)
	if errText != "" {
		t.Fatalf("ctl %q: %s", args, errText)
	}
	return r
}

func ctlFails(t *testing.T, repo, dir, want string, args ...string) {
	t.Helper()
	if _, errText := ctlRun(t, repo, dir, "", args...); !strings.Contains(errText, want) {
		t.Errorf("ctl %q: error %q, want one with %q", args, errText, want)
	}
}

// TestCtl drives the comments of a running rexdiff as an agent does.
func TestCtl(t *testing.T) {
	repo := newRepo(t)
	rex := newRex(t, repo)
	dir := ctlDir(t)
	tm := start(t, repo, opts{rex: rex, env: []string{"REXDIFF_CTL_DIR=" + dir}})
	tm.waitFor("send → 1 agent", "return x")

	info := ctlOK(t, repo, dir, "info").Info
	if info == nil || info.Root != repo || info.Block != "block:self" || !strings.Contains(strings.Join(info.Files, " "), "a.go") {
		t.Fatalf("info = %+v", info)
	}

	add := ctlOK(t, repo, dir, "add", "a.go:4-5", "merge these").Comment
	if add == nil || add.ID != 1 || add.Location != "a.go:4-5" || add.Side != "new" {
		t.Fatalf("add = %+v", add)
	}
	tm.waitFor("💬 merge these", "agent added a comment")
	r, errText := ctlRun(t, repo, dir, "why\nreturn 1?", "add", "-old", "a.go:4", "-")
	if errText != "" || r.Comment.Location != "a.go:4 (removed)" {
		t.Fatalf("add -old = %+v, %s", r.Comment, errText)
	}
	tm.waitFor("💬 why")

	list := ctlOK(t, repo, dir, "list").Comments
	if len(list) != 2 {
		t.Fatalf("list = %+v", list)
	}

	ctlOK(t, repo, dir, "edit", "1", "merge them")
	tm.waitFor("💬 merge them")
	moved := ctlOK(t, repo, dir, "edit", "-lines", "5", "1").Comment
	if moved.Start != 5 || moved.End != 5 || moved.Text != "merge them" {
		t.Errorf("edit -lines = %+v", moved)
	}
	ctlOK(t, repo, dir, "rm", "2")
	tm.waitGone("💬 why")

	ctlFails(t, repo, dir, "not in the changes", "add", "nope.go:1", "x")
	ctlFails(t, repo, dir, "lines on the new side", "add", "a.go:99", "x")
	ctlFails(t, repo, dir, "no comment 7", "edit", "7", "x")
	ctlFails(t, repo, dir, "no agent ghost", "send", "-to", "ghost")

	// The user's box keeps the comment that it edits.
	tm.keys("l", "e")
	tm.waitFor("enter save")
	ctlFails(t, repo, dir, "the user is editing comment 1", "rm", "1")
	tm.keys("esc")
	tm.waitGone("enter save")
	tm.keys("esc")

	sent := ctlOK(t, repo, dir, "send").Sent
	if sent == nil || sent.Agent != "agent" || sent.Comments != 1 {
		t.Fatalf("send = %+v", sent)
	}
	rex.expectCalls(t, `"payload":{"text":"a.go:5\n+\treturn x\nmerge them"}`)
	tm.waitGone("💬")
	if list := ctlOK(t, repo, dir, "list").Comments; len(list) != 0 {
		t.Errorf("after the send, list = %+v", list)
	}
}

func TestCtlNoRexdiff(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctlFails(t, repo, ctlDir(t), "no rexdiff runs", "-wait", "0", "list")
}

// TestCtlWait calls ctl before rexdiff starts, as an agent that opens
// rexdiff and comments at once.
func TestCtlWait(t *testing.T) {
	repo := newRepo(t)
	dir := ctlDir(t)
	type result struct {
		r       ctlResult
		errText string
	}
	done := make(chan result, 1)
	go func() {
		r, errText := ctlRun(t, repo, dir, "", "-wait", "20s", "add", "a.go:4", "early")
		done <- result{r, errText}
	}()
	tm := start(t, repo, opts{env: []string{"REXDIFF_CTL_DIR=" + dir}})
	res := <-done
	if res.errText != "" || res.r.Comment == nil || res.r.Comment.ID != 1 {
		t.Fatalf("add before the start = %+v, %q", res.r.Comment, res.errText)
	}
	tm.waitFor("💬 early")
}
