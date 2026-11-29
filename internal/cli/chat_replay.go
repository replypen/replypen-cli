package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/render"
)

// chatReplayCmd runs a flat scenario file through the same send/decide paths as the single verbs, so one
// file proves a conversation locally (scripted), on staging and on prod alike.
func chatReplayCmd(e *env) *cobra.Command {
	var token, origin, sessionID string
	var lane chatLane
	var allowDecide bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "replay <file>",
		Short: "Run a chat scenario file (send, answer, decide, expect) and tabulate each step",
		Long: "One step per line, `#` comments, `---` starts a fresh conversation:\n" +
			"  send: <text>            a user turn (a bare line is a send too)\n" +
			"  send <<END … END        a multi-line turn (pasted text) up to a line holding only END\n" +
			"  answer: k=v [k=v …]     answer the open question set\n" +
			"  decide: <kind> <move>   press <move> on the newest open card of <kind>, then wait like decide --wait\n" +
			"  expect: <regex>         the latest answer matches (Go regexp; (?i) for case-insensitive)\n" +
			"  expect-card: <kind> [state]   the view lists a card of <kind> (in <state>)\n" +
			"  expect-state: <state>   the view state (idle, waiting, running, closed)\n" +
			"Header lines before the first step set defaults the flags override: lane:, tier:, intent:,\n" +
			"integration:, action:. Each step waits for the conversation to settle. A failed expect is reported\n" +
			"and the run stops there, non-zero. A file with a decide step needs --allow-decide, and an explicit\n" +
			"--project on any non-local server. `-o json` prints the step array.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sc, err := readReplayScenario(args[0])
			if err != nil {
				return err
			}
			sc.applyHeaders(&lane)
			if err := lane.validate(); err != nil {
				return err
			}
			if sessionID != "" && lane.intent != "" {
				return fmt.Errorf("--intent opens a new conversation; drop --session")
			}
			if sc.decides() && !allowDecide {
				return fmt.Errorf("%s presses card buttons (decide:); pass --allow-decide to run it", args[0])
			}
			plane, c, err := resolveChatPlane(e, lane, token, origin)
			if err != nil {
				return err
			}
			if sc.decides() && !localServer(e.resolved.BaseURL) && (!cmd.Flags().Changed("project") || strings.TrimSpace(e.project) == "") {
				return fmt.Errorf("a decide: scenario against %s needs an explicit --project", e.resolved.BaseURL)
			}
			ctx, cancel := context.WithTimeout(e.ctx(), timeout)
			defer cancel()
			steps, failed := runReplay(ctx, e, c, plane, sc, sessionID)
			if e.jsonOut() {
				if steps == nil {
					steps = []render.ReplayStep{}
				}
				raw, err := json.Marshal(steps)
				if err != nil {
					return err
				}
				if err := e.renderJSON("chat-replay", raw); err != nil {
					return err
				}
				return failed
			}
			render.ChatReplay(e.out, steps)
			return failed
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "embed chat token (default: RC_CHAT_TOKEN)")
	cmd.Flags().StringVar(&origin, "origin", "", "embedding-page origin (default: token origin claim)")
	cmd.Flags().StringVar(&sessionID, "session", "", "continue this existing session (until the first ---)")
	cmd.Flags().BoolVar(&allowDecide, "allow-decide", false, "let decide: steps press card buttons (they change real state: a brain commit, an action run)")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Minute, "give up on the whole scenario after this long")
	lane.flags(cmd, true)
	return cmd
}

// replayLine is one parsed step.
type replayLine struct {
	kind string // send | answer | decide | expect | expect-card | expect-state | ---
	arg  string
	line int
}

type replayScenario struct {
	headers map[string]string
	steps   []replayLine
}

const replaySessionBreak = "---"

var replayHeaders = map[string]bool{"lane": true, "tier": true, "intent": true, "integration": true, "action": true}

var replaySteps = map[string]bool{"send": true, "answer": true, "decide": true, "expect": true, "expect-card": true, "expect-state": true}

func (sc replayScenario) applyHeaders(l *chatLane) {
	for key, dst := range map[string]*string{"lane": &l.lane, "tier": &l.tier, "intent": &l.intent, "integration": &l.integration, "action": &l.action} {
		if *dst == "" {
			*dst = sc.headers[key]
		}
	}
}

func (sc replayScenario) decides() bool {
	for _, s := range sc.steps {
		if s.kind == "decide" {
			return true
		}
	}
	return false
}

// readReplayScenario parses the step file.
func readReplayScenario(path string) (replayScenario, error) {
	f, err := os.Open(path)
	if err != nil {
		return replayScenario{}, err
	}
	defer func() { _ = f.Close() }()
	sc := replayScenario{headers: map[string]string{}}
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64<<10), 1<<20)
	n, sends := 0, 0
	for scan.Scan() {
		n++
		line := strings.TrimSpace(scan.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line == replaySessionBreak {
			sc.steps = append(sc.steps, replayLine{kind: replaySessionBreak, line: n})
			continue
		}
		if rest, ok := strings.CutPrefix(line, "send <<"); ok {
			marker, start := strings.TrimSpace(rest), n
			if marker == "" {
				return sc, fmt.Errorf("%s:%d: send << needs an end marker", path, n)
			}
			var body []string
			closed := false
			for scan.Scan() {
				n++
				if strings.TrimSpace(scan.Text()) == marker {
					closed = true
					break
				}
				body = append(body, scan.Text())
			}
			if !closed {
				return sc, fmt.Errorf("%s:%d: send <<%s is never closed", path, start, marker)
			}
			sc.steps = append(sc.steps, replayLine{kind: "send", arg: strings.Join(body, "\n"), line: start})
			sends++
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		switch {
		case ok && replayHeaders[key]:
			if len(sc.steps) > 0 {
				return sc, fmt.Errorf("%s:%d: header %q after the first step", path, n, key)
			}
			sc.headers[key] = val
		case ok && replaySteps[key]:
			if val == "" {
				return sc, fmt.Errorf("%s:%d: %s: needs a value", path, n, key)
			}
			if key == "expect" {
				if _, err := regexp.Compile(val); err != nil {
					return sc, fmt.Errorf("%s:%d: expect: %w", path, n, err)
				}
			}
			if key == "decide" && len(strings.Fields(val)) != 2 {
				return sc, fmt.Errorf("%s:%d: decide: wants <kind> <move>", path, n)
			}
			if key == "send" {
				sends++
			}
			sc.steps = append(sc.steps, replayLine{kind: key, arg: val, line: n})
		default:
			sc.steps = append(sc.steps, replayLine{kind: "send", arg: line, line: n})
			sends++
		}
	}
	if err := scan.Err(); err != nil {
		return sc, err
	}
	if sends == 0 {
		return sc, fmt.Errorf("%s has no messages", path)
	}
	return sc, nil
}

// runReplay executes the steps in order and stops at the first failed step.
func runReplay(ctx context.Context, e *env, c *client.Client, plane chatPlane, sc replayScenario, session string) ([]render.ReplayStep, error) {
	var out []render.ReplayStep
	var failed error
	fail := func(step *render.ReplayStep, msg string) {
		step.Error = msg
		if failed == nil {
			failed = fmt.Errorf("step %d (line %d, %s): %s", step.N, step.Line, step.Kind, msg)
		}
	}
	first := true
	var view client.ChatSessionView
	n := 0
	for _, s := range sc.steps {
		if s.kind == replaySessionBreak {
			session, first, view = "", true, client.ChatSessionView{}
			continue
		}
		n++
		step := render.ReplayStep{N: n, Line: s.line, Kind: s.kind, Arg: s.arg}
		started := time.Now()
		stop := false
		switch s.kind {
		case "send", "answer":
			tier := ""
			if first {
				tier = plane.lane.tier
			}
			var msg, answers []string
			if s.kind == "send" {
				msg = []string{s.arg}
			} else if session == "" {
				fail(&step, "answer: before any send")
				stop = true
				break
			} else {
				answers = strings.Fields(s.arg)
			}
			turn, err := sendChatTurn(ctx, e, c, plane, session, tier, msg, answers, io.Discard)
			step.RunID, step.Tier = turn.RunID, turn.Tier
			if turn.SessionID == "" {
				fail(&step, err.Error())
				stop = true
				break
			}
			session, first = turn.SessionID, false
			if err != nil {
				fail(&step, err.Error())
			}
			_, v, verr := plane.settledView(ctx, c, session)
			if verr != nil {
				fail(&step, verr.Error())
				stop = true
				break
			}
			view = v
		case "decide":
			f := strings.Fields(s.arg)
			card, ok := newestCard(view, f[0])
			if !ok {
				fail(&step, "no open "+f[0]+" card in the view")
				break
			}
			move, err := findMove(card, f[1])
			if err != nil {
				fail(&step, err.Error())
				break
			}
			res, _, v, err := decideMove(ctx, plane, c, session, view, card, move, move.Body, true)
			step.RunID = res.Continuation
			if err != nil {
				fail(&step, err.Error())
			}
			if res.Decision != nil {
				view = v
			}
		case "expect":
			if !regexp.MustCompile(s.arg).MatchString(view.LastAnswer) {
				fail(&step, "answer does not match")
			}
		case "expect-card":
			f := strings.Fields(s.arg)
			if !viewHasCard(view, f[0], strings.Join(f[1:], " ")) {
				fail(&step, "no such card in the view")
			}
		case "expect-state":
			if view.State != s.arg {
				fail(&step, "state is "+view.State)
			}
		}
		step.Secs = time.Since(started).Seconds()
		step.SessionID, step.State, step.Answer, step.Cards = session, view.State, view.LastAnswer, cardSummaries(view)
		out = append(out, step)
		if !e.jsonOut() {
			_, _ = fmt.Fprintf(e.err, "[%d] %s %.1fs %s\n", step.N, step.Kind, step.Secs, okOr(step.Error))
		}
		// Any failure stops the run: a later decide must never press a card the scenario did not expect.
		if stop || step.Error != "" {
			return out, failed
		}
	}
	return out, failed
}

// localServer: a dev box on this machine, where a decide: scenario needs no explicit --project.
func localServer(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func newestCard(v client.ChatSessionView, kind string) (client.ChatViewCard, bool) {
	for i := len(v.Cards) - 1; i >= 0; i-- {
		if c := v.Cards[i]; c.Kind == kind && c.Open {
			return c, true
		}
	}
	return client.ChatViewCard{}, false
}

func viewHasCard(v client.ChatSessionView, kind, state string) bool {
	for _, c := range v.Cards {
		if c.Kind == kind && (state == "" || c.State == state) {
			return true
		}
	}
	return false
}

func cardSummaries(v client.ChatSessionView) []string {
	var out []string
	for _, c := range v.Cards {
		out = append(out, c.Ref+" "+c.State)
	}
	return out
}

func okOr(err string) string {
	if err == "" {
		return "ok"
	}
	return "FAIL: " + err
}
