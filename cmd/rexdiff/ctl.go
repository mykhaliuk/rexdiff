package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mykhaliuk/rexdiff/ctl"
)

const ctlUsage = `usage: rexdiff ctl [-block ID] [-socket PATH] COMMAND [ARGS]

Reads and changes the review comments of a running rexdiff, as if the
user typed them. The comments live only in that rexdiff. Each command
prints its result as JSON.

commands:
  info                         the repository, scope and changed files
  list                         the comments, with their IDs
  add [-old] PATH:LINE[-LINE] TEXT
                               comment on lines of a changed file; -old
                               selects the removed lines
  edit [-lines LINE[-LINE]] [-old] ID [TEXT]
                               change the text or the lines of a comment
  rm ID                        remove a comment
  send [-to AGENT]             paste the comments into an agent, as the
                               send key does; AGENT is a block ID or name

TEXT "-" reads the text from stdin.

Without -block and -socket, ctl selects the only rexdiff that shows the
repository of the current directory. ctl waits for a rexdiff that starts
or loads its changes, up to -wait.

flags:
`

func runCtl(ctx context.Context, env, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("rexdiff ctl", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, ctlUsage)
		flags.PrintDefaults()
	}
	block := flags.String("block", "", "the Rex block of rexdiff")
	socket := flags.String("socket", "", "the socket of rexdiff")
	wait := flags.Duration("wait", 10*time.Second,
		"how long to wait for a rexdiff that starts or loads its changes")
	if err := flags.Parse(args); err != nil {
		return usageError(err)
	}
	if flags.NArg() == 0 {
		flags.Usage()
		return errUsage
	}
	req, err := ctlRequest(flags.Arg(0), flags.Args()[1:], stdin, stderr)
	if err != nil {
		return err
	}
	resp, err := callWait(ctx, env, *socket, *block, *wait, req)
	if err != nil {
		return err
	}
	b, err := json.Marshal(resp, jsontext.Multiline(true))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\n", b)
	return err
}

const retryEvery = 200 * time.Millisecond

// callWait retries until wait ends while no rexdiff matches, or while it
// loads the changes. An agent can then start rexdiff and call it at once.
func callWait(ctx context.Context, env []string, socket, block string, wait time.Duration, req ctl.Request) (ctl.Response, error) {
	dir, err := os.Getwd()
	if err != nil {
		return ctl.Response{}, err
	}
	until := time.Now().Add(wait)
	for {
		path := socket
		var err error
		if path == "" {
			path, err = ctl.Find(ctx, ctl.Dir(env), dir, block)
		}
		var resp ctl.Response
		retry := errors.Is(err, ctl.ErrNotFound)
		if err == nil {
			resp, err = ctl.Call(ctx, path, req)
			// The socket of a starting rexdiff can be missing.
			retry = socket != "" && errors.Is(err, os.ErrNotExist)
		}
		if err == nil && resp.Error != "" {
			err, retry = errors.New(resp.Error), resp.Retry
		}
		if err == nil || !retry || time.Now().Add(retryEvery).After(until) {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return resp, context.Cause(ctx)
		case <-time.After(retryEvery):
		}
	}
}

// ctlRequest parses the arguments of one command.
func ctlRequest(cmd string, args []string, stdin io.Reader, stderr io.Writer) (ctl.Request, error) {
	flags := flag.NewFlagSet("rexdiff ctl "+cmd, flag.ContinueOnError)
	flags.SetOutput(stderr)
	req := ctl.Request{Op: cmd}
	var old bool
	var lines, to string
	var want func(n int) bool
	switch cmd {
	case ctl.OpInfo, ctl.OpList:
		want = func(n int) bool { return n == 0 }
	case ctl.OpAdd:
		flags.BoolVar(&old, "old", false, "comment on removed lines")
		want = func(n int) bool { return n == 2 }
	case ctl.OpEdit:
		flags.StringVar(&lines, "lines", "", "the new lines, LINE or LINE-LINE")
		flags.BoolVar(&old, "old", false, "with -lines: removed lines")
		want = func(n int) bool { return n == 1 || n == 2 }
	case ctl.OpRm:
		want = func(n int) bool { return n == 1 }
	case ctl.OpSend:
		flags.StringVar(&to, "to", "", "the block ID or name of the agent")
		want = func(n int) bool { return n == 0 }
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", cmd, ctlUsage)
		return req, errUsage
	}
	if err := flags.Parse(args); err != nil {
		return req, usageError(err)
	}
	rest := flags.Args()
	if !want(len(rest)) {
		fmt.Fprintf(stderr, "wrong number of arguments for %s\n%s", cmd, ctlUsage)
		return req, errUsage
	}
	if old {
		req.Side = ctl.SideOld
	}
	req.To = to
	var err error
	switch cmd {
	case ctl.OpAdd:
		loc := rest[0]
		i := strings.LastIndexByte(loc, ':')
		if i <= 0 {
			return req, fmt.Errorf("%q is not PATH:LINE or PATH:LINE-LINE", loc)
		}
		req.Path = loc[:i]
		if req.Start, req.End, err = parseLines(loc[i+1:]); err != nil {
			return req, err
		}
		req.Text, err = ctlText(rest[1], stdin)
	case ctl.OpEdit:
		if req.ID, err = strconv.Atoi(rest[0]); err != nil {
			return req, fmt.Errorf("comment ID %q is not a number", rest[0])
		}
		if lines != "" {
			if req.Start, req.End, err = parseLines(lines); err != nil {
				return req, err
			}
		}
		if len(rest) == 2 {
			req.Text, err = ctlText(rest[1], stdin)
		}
	case ctl.OpRm:
		if req.ID, err = strconv.Atoi(rest[0]); err != nil {
			return req, fmt.Errorf("comment ID %q is not a number", rest[0])
		}
	}
	return req, err
}

func parseLines(s string) (start, end int, err error) {
	a, b, isRange := strings.Cut(s, "-")
	start, err = strconv.Atoi(a)
	end = start
	if err == nil && isRange {
		end, err = strconv.Atoi(b)
	}
	if err != nil || start < 1 || end < start {
		return 0, 0, fmt.Errorf("%q is not LINE or LINE-LINE", s)
	}
	return start, end, nil
}

func ctlText(arg string, stdin io.Reader) (string, error) {
	if arg != "-" {
		return arg, nil
	}
	b, err := io.ReadAll(stdin)
	return string(b), err
}
