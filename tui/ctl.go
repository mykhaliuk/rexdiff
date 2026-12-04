package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mykhaliuk/rexdiff/ctl"
	"github.com/mykhaliuk/rexdiff/diff"
	"github.com/mykhaliuk/rexdiff/rex"
)

var errLoading = errors.New("the changes are still loading, try again")

// ctlMsg is a call from another process. Update answers it on reply,
// which has room for the answer.
type ctlMsg struct {
	req   ctl.Request
	reply chan<- ctl.Response
}

// serveCtl serves calls until ctx is done. A failure only goes to the log,
// because rexdiff works without the socket.
func serveCtl(ctx context.Context, o Options, program *tea.Program, log func(string, ...any)) func() {
	block := ""
	if o.Rex != nil {
		block = o.Rex.Block()
	}
	ln, err := ctl.Listen(ctx, ctl.Dir(o.Env), ctl.SocketName(block, os.Getpid()))
	if err != nil {
		log("control socket failed", "err", err)
		return nil
	}
	return func() {
		ctl.Serve(ctx, ln, func(ctx context.Context, req ctl.Request) ctl.Response {
			reply := make(chan ctl.Response, 1)
			program.Send(ctlMsg{req: req, reply: reply})
			select {
			case resp := <-reply:
				return resp
			case <-ctx.Done():
				return ctl.Response{Error: "no answer: " + context.Cause(ctx).Error()}
			}
		})
	}
}

func (m *model) onCtl(msg ctlMsg) tea.Cmd {
	if msg.req.Op == ctl.OpSend {
		cmd, err := m.ctlSend(msg)
		if err != nil {
			msg.reply <- ctl.Response{Error: err.Error()}
		}
		return cmd
	}
	resp, err := m.ctlCall(msg.req)
	if err != nil {
		resp = ctl.Response{Error: err.Error(), Retry: errors.Is(err, errLoading)}
	}
	msg.reply <- resp
	return nil
}

func (m *model) ctlCall(req ctl.Request) (ctl.Response, error) {
	switch req.Op {
	case ctl.OpInfo:
		return ctl.Response{Info: m.ctlInfo()}, nil
	case ctl.OpList:
		list := []ctl.Comment{}
		for _, c := range m.comments.All() {
			list = append(list, *m.ctlComment(c))
		}
		return ctl.Response{Comments: list}, nil
	case ctl.OpAdd:
		if strings.TrimSpace(req.Text) == "" {
			return ctl.Response{}, errors.New("no text")
		}
		c, err := m.newCtlComment(req)
		if err != nil {
			return ctl.Response{}, err
		}
		c.Text = strings.TrimSpace(req.Text)
		id := m.comments.Add(c)
		m.afterCtlChange("agent added a comment")
		return ctl.Response{Comment: m.ctlComment(m.comments.Find(id))}, nil
	case ctl.OpEdit:
		return m.ctlEdit(req)
	case ctl.OpRm:
		if _, err := m.ctlTarget(req.ID); err != nil {
			return ctl.Response{}, err
		}
		m.comments.Delete(req.ID)
		m.afterCtlChange("agent removed a comment")
		return ctl.Response{}, nil
	}
	return ctl.Response{}, fmt.Errorf("unknown op %q", req.Op)
}

func (m *model) ctlInfo() *ctl.Info {
	info := &ctl.Info{
		Root:     m.repo.Root(),
		PID:      os.Getpid(),
		Loaded:   m.changesLoaded,
		Scope:    string(m.scope),
		Rev:      m.diffRev(),
		Files:    []string{},
		Comments: m.comments.Len(),
	}
	if m.rex != nil {
		info.Block = m.rex.Block()
	}
	for _, f := range m.changes.files {
		info.Files = append(info.Files, f.Path)
	}
	return info
}

func (m *model) ctlComment(c *diff.Comment) *ctl.Comment {
	side := ctl.SideNew
	if c.Side == diff.SideOld {
		side = ctl.SideOld
	}
	return &ctl.Comment{
		ID: c.ID, Path: c.Path, Side: side, Start: c.Start, End: c.End,
		Text: c.Text, Location: c.Location(), Stale: m.commentStale(c),
		InDiff: c.Anchor.InDiff, Rev: c.Anchor.Rev,
	}
}

// newCtlComment returns a comment without text on the lines of req, in
// the diff that the Changes tab shows. It does not depend on the cursor.
func (m *model) newCtlComment(req ctl.Request) (diff.Comment, error) {
	var side diff.Side
	switch req.Side {
	case "", ctl.SideNew:
		side = diff.SideNew
	case ctl.SideOld:
		side = diff.SideOld
	default:
		return diff.Comment{}, fmt.Errorf("side %q is not %q or %q", req.Side, ctl.SideNew, ctl.SideOld)
	}
	start, end := req.Start, max(req.End, req.Start)
	if start < 1 {
		return diff.Comment{}, errors.New("no lines: start must be 1 or more")
	}
	if !m.changesLoaded {
		return diff.Comment{}, errLoading
	}
	i := slices.IndexFunc(m.changes.files, func(f changedFile) bool { return f.Path == req.Path })
	if i < 0 {
		return diff.Comment{}, fmt.Errorf("%s is not in the changes", req.Path)
	}
	f := m.changes.files[i]
	if f.Err != nil {
		return diff.Comment{}, fmt.Errorf("%s: %w", f.Path, f.Err)
	}
	// Open all folds, so that each line of the file has a row.
	rows := diff.Render(f.Path, f.OldText, f.NewText, diff.Options{
		Expanded: func(diff.Fold) bool { return true },
	}).Rows
	lo := slices.IndexFunc(rows, func(r diff.Row) bool { return r.Line(side) == start })
	hi := slices.IndexFunc(rows, func(r diff.Row) bool { return r.Line(side) == end })
	if lo < 0 || hi < 0 {
		n, name := len(diff.SplitLines(f.NewText)), ctl.SideNew
		if side == diff.SideOld {
			n, name = len(diff.SplitLines(f.OldText)), ctl.SideOld
		}
		return diff.Comment{}, fmt.Errorf("%s has %d lines on the %s side", f.Path, n, name)
	}
	// Continued rows wrap a line. Without a width limit, there are none.
	for hi+1 < len(rows) && rows[hi+1].Continued {
		hi++
	}
	c := diff.NewComment(f.Path, side, rows[lo:hi+1], f.OldText, f.NewText)
	c.Anchor = m.anchorOf(tabChanges)
	return c, nil
}

// ctlTarget refuses the comment that the user is editing, because the save
// of the box would add it again.
func (m *model) ctlTarget(id int) (*diff.Comment, error) {
	c := m.comments.Find(id)
	switch {
	case c == nil:
		return nil, fmt.Errorf("no comment %d", id)
	case m.mode == modeComment && m.draft != nil && m.draft.editID == id:
		return nil, fmt.Errorf("the user is editing comment %d", id)
	}
	return c, nil
}

func (m *model) ctlEdit(req ctl.Request) (ctl.Response, error) {
	c, err := m.ctlTarget(req.ID)
	if err != nil {
		return ctl.Response{}, err
	}
	text := strings.TrimSpace(req.Text)
	if text == "" && req.Start == 0 {
		return ctl.Response{}, errors.New("nothing to change: give a text or lines")
	}
	if req.Start != 0 {
		if req.Side == "" && c.Side == diff.SideOld {
			req.Side = ctl.SideOld
		}
		req.Path = c.Path
		moved, err := m.newCtlComment(req)
		if err != nil {
			return ctl.Response{}, err
		}
		moved.ID, moved.Text = c.ID, c.Text
		*c = moved
	}
	if text != "" {
		c.Text = text
	}
	m.afterCtlChange("agent changed a comment")
	return ctl.Response{Comment: m.ctlComment(c)}, nil
}

// afterCtlChange shows a change of the comments. A comment can open a
// fold, so the diff renders again.
func (m *model) afterCtlChange(note string) {
	if m.inCommentsOverlay() {
		if m.comments.Len() == 0 {
			m.closeOverlay()
		} else {
			m.setCommentItems(m.overlay)
		}
	}
	m.rerender()
	m.flash(note)
}

// ctlSend sends without a picker. The answer goes out when the send
// ends, in onSent.
func (m *model) ctlSend(msg ctlMsg) (tea.Cmd, error) {
	switch {
	case m.comments.Len() == 0:
		return nil, errors.New("no comments")
	case len(m.reviewText()) > maxSend:
		return nil, errors.New("review too large to send")
	case m.rex == nil:
		return nil, errors.New("not in Rex")
	case m.sends > 0:
		return nil, errors.New("a send runs, try again")
	case m.mode == modeComment && m.draft != nil && m.draft.editID != 0:
		// The send would remove the comment, and the save would add it again.
		return nil, fmt.Errorf("the user is editing comment %d", m.draft.editID)
	}
	m.sends++
	m.flash("sending…")
	c, repo := m.rex, m.repo
	text, sent := m.reviewText(), m.commentTexts()
	focus, last, to := m.cfg.focusesAgent(), m.lastSent, msg.req.To
	return m.timed(2*rexTimeout, "send", func(ctx context.Context) tea.Msg {
		agents, err := c.Agents(ctx)
		if err != nil {
			return sentMsg{err: fmt.Errorf("list agents: %w", err), reply: msg.reply}
		}
		a, err := pickAgent(agents, to, last, func(dir string) bool { return dir == "" || repo.Contains(dir) })
		if err != nil {
			return sentMsg{err: err, reply: msg.reply}
		}
		return sentMsg{agent: a, sent: sent, err: sendReview(ctx, c, a, text, focus), reply: msg.reply}
	}), nil
}

// pickAgent selects the agent named by to. Without to, it selects the
// agent of the last send, or else the only agent in the repository.
func pickAgent(agents []rex.Agent, to, last string, inRepo func(string) bool) (rex.Agent, error) {
	names := func(as []rex.Agent) string {
		var s []string
		for _, a := range as {
			s = append(s, a.Name+" ("+a.Block+")")
		}
		return strings.Join(s, ", ")
	}
	if to != "" {
		i := slices.IndexFunc(agents, func(a rex.Agent) bool {
			return a.Block == to || a.Block == "block:"+to || a.Name == to
		})
		if i < 0 {
			return rex.Agent{}, fmt.Errorf("no agent %s, only: %s", to, names(agents))
		}
		return agents[i], nil
	}
	if i := slices.IndexFunc(agents, func(a rex.Agent) bool { return a.Block == last }); last != "" && i >= 0 {
		return agents[i], nil
	}
	here := slices.DeleteFunc(slices.Clone(agents), func(a rex.Agent) bool { return !inRepo(a.Cwd) })
	if len(here) == 0 {
		here = agents
	}
	switch len(here) {
	case 0:
		return rex.Agent{}, errors.New("no agent in this session")
	case 1:
		return here[0], nil
	}
	return rex.Agent{}, fmt.Errorf("several agents, select one with to: %s", names(here))
}
