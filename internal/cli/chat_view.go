package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/render"
)

// The session view is the agent-facing half of `send`, `session` and `decide`: the server's own document
// of what a person sees and can do (latest answer, open question set, cards and their moves). The CLI
// renders it and posts a move back verbatim; it knows no card kinds, outcome words or id fields.

// chatViewPollInterval paces view re-reads while a card is busy or a turn is settling; a var for tests.
var chatViewPollInterval = 2 * time.Second

// viewFlags are the plane flags the printed next commands re-use.
func (p chatPlane) viewFlags() string {
	if p.lane.dashboard() {
		f := " --lane " + p.lane.lane + " --project " + p.project
		if p.tenant != "" {
			f += " --tenant " + p.tenant
		}
		return f
	}
	return ` --token "$RC_CHAT_TOKEN"`
}

// readSession reads the transcript + view of one session on the plane.
func (p chatPlane) readSession(ctx context.Context, c *client.Client, sessionID string) (json.RawMessage, client.ChatSessionView, error) {
	var raw json.RawMessage
	var err error
	if p.lane.dashboard() {
		raw, err = c.DashboardChatSession(ctx, p.project, p.tenant, sessionID)
	} else {
		raw, err = c.ChatSession(ctx, p.project, p.origin, p.token, sessionID)
	}
	if err != nil {
		return nil, client.ChatSessionView{}, err
	}
	v, err := client.DecodeSessionView(raw)
	return raw, v, err
}

// move posts one advertised move.
func (p chatPlane) move(ctx context.Context, c *client.Client, sessionID string, m client.ChatViewMove, body map[string]any) (json.RawMessage, error) {
	if p.lane.dashboard() {
		return c.DashboardChatSessionMove(ctx, p.project, p.tenant, sessionID, m.Target, body)
	}
	return c.ChatSessionMove(ctx, p.project, p.origin, p.token, sessionID, m.Target, body)
}

// follow streams a run of the session to completion (frames discarded; the view carries the result).
func (p chatPlane) follow(ctx context.Context, c *client.Client, sessionID, runID string) error {
	var err error
	if p.lane.dashboard() {
		_, _, err = c.DashboardChatFollow(ctx, p.project, p.tenant, sessionID, runID, io.Discard)
	} else {
		_, _, err = c.ChatFollow(ctx, p.project, p.origin, p.token, sessionID, runID, io.Discard)
	}
	return err
}

// settledView re-reads the view until no turn is running and no card is busy, following a running turn's
// stream rather than polling it.
func (p chatPlane) settledView(ctx context.Context, c *client.Client, sessionID string) (json.RawMessage, client.ChatSessionView, error) {
	for {
		raw, v, err := p.readSession(ctx, c, sessionID)
		if err != nil {
			return raw, v, err
		}
		if v.State == "running" && v.ActiveRunID != "" {
			if err := p.follow(ctx, c, sessionID, v.ActiveRunID); err != nil && ctx.Err() != nil {
				return raw, v, err
			}
			continue
		}
		if v.State != "running" && !anyBusy(v) {
			return raw, v, nil
		}
		select {
		case <-ctx.Done():
			return raw, v, fmt.Errorf("conversation still busy: %w", ctx.Err())
		case <-time.After(chatViewPollInterval):
		}
	}
}

func anyBusy(v client.ChatSessionView) bool {
	for _, c := range v.Cards {
		if c.Busy {
			return true
		}
	}
	return false
}

// printView renders the view (table) or the handles + view (json).
func (e *env) printView(p chatPlane, sessionID string, v client.ChatSessionView, handles map[string]any) error {
	if e.jsonOut() {
		if handles == nil {
			handles = map[string]any{}
		}
		handles["session_id"] = sessionID
		raw, err := render.ChatViewJSON(handles, v)
		if err != nil {
			return err
		}
		return e.renderJSON("chat-view", raw)
	}
	render.ChatView(e.out, v, render.ChatViewTarget{Flags: p.viewFlags(), SessionID: sessionID})
	return nil
}

// findCard resolves a card argument against the view: its ref (`brain-changes/<id>`), its id, the frame
// id `send --raw` prints (`bc_<id>`), or a unique id prefix of at least 6 characters.
func findCard(v client.ChatSessionView, arg string) (client.ChatViewCard, error) {
	arg = strings.TrimSpace(arg)
	bare := cardIDArg(arg)
	var prefix []client.ChatViewCard
	for _, c := range v.Cards {
		if c.Ref == arg || c.ID == bare {
			return c, nil
		}
		if len(bare) >= 6 && strings.HasPrefix(c.ID, bare) {
			prefix = append(prefix, c)
		}
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	var refs []string
	for _, c := range v.Cards {
		refs = append(refs, c.Ref)
	}
	if len(refs) == 0 {
		return client.ChatViewCard{}, fmt.Errorf("card %q not found: the conversation shows no cards", arg)
	}
	return client.ChatViewCard{}, fmt.Errorf("card %q not found; cards shown: %s", arg, strings.Join(refs, ", "))
}

// findMove picks a move by outcome or label (case-insensitive).
func findMove(c client.ChatViewCard, want string) (client.ChatViewMove, error) {
	for _, m := range c.Moves {
		if strings.EqualFold(m.Outcome, want) || strings.EqualFold(m.Label, want) {
			return m, nil
		}
	}
	var opts []string
	for _, m := range c.Moves {
		opts = append(opts, m.Outcome+" ("+m.Label+")")
	}
	if len(opts) == 0 {
		msg := fmt.Sprintf("card %s is %s and offers no move", c.Ref, c.State)
		if c.Hint != "" {
			msg += ": " + c.Hint
		}
		return client.ChatViewMove{}, fmt.Errorf("%s", msg)
	}
	return client.ChatViewMove{}, fmt.Errorf("card %s has no move %q; moves: %s", c.Ref, want, strings.Join(opts, ", "))
}

// decideResult is what one `decide` did: the decision response and, with --wait, what followed.
type decideResult struct {
	Decision     json.RawMessage `json:"decision"`
	Continuation string          `json:"continuation_run_id,omitempty"`
	Card         string          `json:"card"`
	Outcome      string          `json:"outcome"`
}

// decideMove posts the move; with wait it follows the continuation turn (re-posting the same decision,
// which is idempotent, until the host names it — the page's own recovery) and waits out a busy card
// (a brain change saving until live or failed).
func decideMove(ctx context.Context, p chatPlane, c *client.Client, sessionID string, before client.ChatSessionView, card client.ChatViewCard, m client.ChatViewMove, body map[string]any, wait bool) (decideResult, json.RawMessage, client.ChatSessionView, error) {
	res := decideResult{Card: card.Ref, Outcome: m.Outcome}
	raw, err := p.move(ctx, c, sessionID, m, body)
	if err != nil {
		return res, nil, before, err
	}
	res.Decision = raw
	res.Continuation = continuationOf(raw)
	if !wait {
		doc, v, err := p.readSession(ctx, c, sessionID)
		return res, doc, v, err
	}
	followed := false
	for {
		if res.Continuation != "" && !followed {
			if err := p.follow(ctx, c, sessionID, res.Continuation); err != nil && ctx.Err() != nil {
				return res, nil, before, err
			}
			followed = true
		}
		doc, v, err := p.settledView(ctx, c, sessionID)
		if err != nil {
			return res, doc, v, err
		}
		if followed {
			return res, doc, v, nil
		}
		if !m.Continues {
			// A move that may still start a turn once something else settles (the last row of an action group):
			// repeat it once now that the conversation is idle and follow anything it names.
			if cont, ok := p.recoverContinuation(ctx, c, sessionID, m, body); ok {
				res.Continuation = cont
				doc, v, err = p.settledView(ctx, c, sessionID)
			}
			return res, doc, v, err
		}
		// No continuation id yet: it was deferred behind a turn still in flight (an unrelated turn may have
		// answered meanwhile, so the view's last run proves nothing). Repeat the decision to ensure it.
		select {
		case <-ctx.Done():
			return res, doc, v, fmt.Errorf("no continuation turn yet: %w", ctx.Err())
		case <-time.After(chatViewPollInterval):
		}
		if raw, err = p.move(ctx, c, sessionID, m, body); err == nil {
			res.Continuation = continuationOf(raw)
		}
	}
}

// recoverContinuation re-posts a decision (idempotent on the host: it returns the recorded projection and
// (re)ensures a continuation a running turn had deferred) and follows the turn it names.
func (p chatPlane) recoverContinuation(ctx context.Context, c *client.Client, sessionID string, m client.ChatViewMove, body map[string]any) (string, bool) {
	raw, err := p.move(ctx, c, sessionID, m, body)
	if err != nil {
		return "", false
	}
	cont := continuationOf(raw)
	if cont == "" {
		return "", false
	}
	_ = p.follow(ctx, c, sessionID, cont)
	return cont, true
}

// decidedState is the card state a decision response reports ("status"), for a card the view no longer
// lists (a settled card from before the person's last typed turn).
func decidedState(raw json.RawMessage) string {
	var out struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Status == "" {
		return "decided"
	}
	return out.Status
}

func continuationOf(raw json.RawMessage) string {
	var out struct {
		ContinuationRunID string `json:"continuation_run_id"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.ContinuationRunID
}

// readMessageText joins the positional message and --file (a path, or - for stdin) into one text part:
// pasted multi-line text stays an ordinary text part, so the host's paste preparation still runs.
func readMessageText(stdin io.Reader, args []string, file string) ([]string, error) {
	if file == "" {
		return args, nil
	}
	var raw []byte
	var err error
	if file == "-" {
		raw, err = io.ReadAll(stdin)
	} else {
		raw, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, err
	}
	text := strings.TrimRight(string(raw), "\n")
	if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
		text = args[0] + "\n\n" + text
	}
	return []string{text}, nil
}
