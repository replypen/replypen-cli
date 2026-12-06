package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/render"
)

// askFlags holds `rp ask`'s flags, bound per-command so each invocation is isolated. Tenant scope is
// normally login-bound; the persistent --tenant remains an explicit override.
type askFlags struct {
	brainRef       string
	tenantBrainRef string
	mirrorRefs     []string
	effort         string
	scenario       string
	from           string
	subject        string
	session        string
	principalKind  string
	principalID    string
	assertedBy     string
	assurance      string
	filePaths      []string
	attachPaths    []string // deprecated --attach alias, merged after --file
	noWait         bool
	simulation     bool
	economy        bool
	mailbox        string
	dryScope       bool
	replayChatRun  string
	replayRuns     []string
	reps           int
	credentialEnv  []string
	timeout        time.Duration
}

const defaultAskFrom = "rp-ask@example.test"

// newAskCmd builds `rp ask "<question>"` — the trigger verb. It POSTs the prompt to /api/v1/runs
// (OAuth-authed, optionally ?project=-scoped), then by DEFAULT waits, polling /runs/{id} until the run
// reaches a terminal status, and prints the same summary as `rp run show <id>`. --no-wait returns the run_id
// immediately. --brain-ref runs the question against a non-main brain ref (a dev/* branch), --tenant-brain-ref
// does the same for the bound tenant's own brain at /tenant, and --mirror-ref
// mounts another ref of a source mirror for this run only — the project dev's "test without pushing main"
// loop. The CLI stays thin: it triggers + polls + renders; all run
// logic lives server-side.
func newAskCmd(e *env) *cobra.Command {
	var f askFlags
	cmd := &cobra.Command{
		Use:   "ask [question]",
		Short: "Trigger a run from a question and wait for the answer",
		Long: "Trigger a run from a question and wait for the answer (--no-wait returns the run id).\n\n" +
			"Which test run?\n" +
			"  --replay-run <run id|run link>  rerun one REAL stored run (inbound email or in-app chat turn) exactly as it " +
			"came in: same tenant, mailbox contract (notes on/off, persona), thread history, triage, principal and PII " +
			"seed, so identity resolves as it did. A simulation: no action executes (auto actions become test proposals), " +
			"nothing is placed, journaled or called back; the original run and thread are untouched. Grounding reads " +
			"LIVE data, so state changed since (an appointment already cancelled) shows as changed. Prints the draft, " +
			"notes and proposed actions, then a short diff against the original. The proof for a brain fix: " +
			"rp ask --replay-run <run> --brain-ref dev/<branch>\n" +
			"  --simulation                    a hand-written question (no stored run to replay); PII in it is prepared fresh.\n" +
			"  rp run retry                    NOT a test: a real production rerun that places a draft and runs auto actions.\n\n" +
			"A replay needs the grant `rp run debug` needs on that run, and the run's PII seed must still be within " +
			"the project's vault TTL. A chat replay takes an optional question that replaces the turn's message; an " +
			"email replay takes none. Combine with --brain-ref / --tenant-brain-ref / --mirror-ref / --effort. Refuses " +
			"--principal-*, --file, --scenario, --from, --subject, --mailbox and --session (the replay keeps the run's " +
			"own). --replay-chat-run is the older chat-only spelling.",
		Args: func(cmd *cobra.Command, args []string) error {
			if f.replaying() {
				return cobra.MaximumNArgs(1)(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			jsonMode := render.IsJSON(e.mode(), e.out)
			if f.replaying() {
				return runAskReplay(e, cmd, &f, args, jsonMode)
			}

			effort, err := normalizeAskEffort(f.effort, cmd.Flags().Changed("effort"))
			if err != nil {
				return err
			}
			scenario, err := normalizeAskScenario(f.scenario)
			if err != nil {
				return err
			}
			principal, err := principalFromFlags(f.principalKind, f.principalID, f.assertedBy, f.assurance)
			if err != nil {
				return err
			}
			mirrorRefs, err := parseMirrorRefs(f.mirrorRefs)
			if err != nil {
				return err
			}

			// --dry-scope: resolve and print the principal scope this run WOULD get, then STOP — no effort,
			// no attachments, no wait, no agent loop (no LLM spend, no run row). A red-team enumeration
			// primitive: flip principal flags and see instantly whether the resolution widens. JSON is a
			// verbatim passthrough of the server's dry-scope body; table renders the resolved record.
			if f.dryScope {
				c, err := e.newClient()
				if err != nil {
					return err
				}
				// Same scenario/sender as a real submit: email_lookup inference reads the sender, so a
				// dry-scope without it would preview the wrong identity axis.
				sender, subject := askEmailFields(scenario, args[0], f.from, f.subject, cmd.Flags().Changed("from"), cmd.Flags().Changed("subject"))
				preview, raw, err := c.DryScope(e.ctx(), client.SubmitRequest{
					Prompt:    args[0],
					Scenario:  scenario,
					SessionID: f.session,
					Tenant:    e.scopeTenant(),
					Sender:    sender,
					Subject:   subject,
					Principal: principal,
					Project:   e.scopeProject(),
				})
				if err != nil {
					return err
				}
				if jsonMode {
					return e.renderJSONInline(raw)
				}
				render.AskDryScope(e.out, preview)
				return nil
			}

			attachments, err := readAskAttachments(append(append([]string(nil), f.filePaths...), f.attachPaths...))
			if err != nil {
				return err
			}
			credentials, err := credentialsFromEnv(f.credentialEnv)
			if err != nil {
				return err
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}

			sender, subject := askEmailFields(scenario, args[0], f.from, f.subject, cmd.Flags().Changed("from"), cmd.Flags().Changed("subject"))

			sub, raw, err := c.Submit(e.ctx(), client.SubmitRequest{
				Prompt:          args[0],
				Scenario:        scenario,
				SessionID:       f.session,
				Tenant:          e.scopeTenant(),
				BrainRef:        f.brainRef,
				TenantBrainRef:  f.tenantBrainRef,
				MirrorRefs:      mirrorRefs,
				Simulation:      f.simulation,
				Mailbox:         f.mailbox,
				ReasoningEffort: effort,
				Speed:           askSpeed(f.economy),
				Sender:          sender,
				Subject:         subject,
				Principal:       principal,
				Attachments:     attachments,
				Credentials:     credentials,
				Project:         e.scopeProject(),
			})
			if err != nil {
				return err
			}

			// --no-wait: emit the run id and return. JSON echoes the verbatim 202 body so `jq -r .run_id`
			// works and no server field is dropped; table prints the id alone (script-capturable) with a
			// poll hint on stderr.
			if f.noWait {
				if jsonMode {
					return e.renderJSONInline(raw)
				}
				_, _ = fmt.Fprintln(e.out, sub.RunID)
				_, _ = fmt.Fprintf(e.err, "submitted — poll with: rp run show %s\n", sub.RunID)
				return nil
			}

			detail, err := waitForRun(e, c, sub, f.timeout)
			if err != nil {
				return err
			}

			// JSON remains a verbatim passthrough of /runs/{id}. Table mode is scenario-aware: email tries
			// the richer /trace bundle for draft/note bodies, raw stays the lean single-answer view.
			if jsonMode {
				_, raw, err := c.RunWithRaw(e.ctx(), detail.RunID, e.scopeProject(), e.scopeTenant())
				if err != nil {
					return err
				}
				return e.renderJSONInline(raw)
			}
			if scenario == "email" {
				full, _ := c.Full(e.ctx(), detail.RunID, e.scopeProject(), e.scopeTenant())
				render.AskEmail(e.out, detail, full)
				return nil
			}
			render.AskRaw(e.out, detail)
			return nil
		},
	}
	cmd.Flags().StringVar(&f.scenario, "scenario", "email", "answer shape: email or raw")
	cmd.Flags().StringVar(&f.from, "from", defaultAskFrom, "sender address for --scenario email")
	cmd.Flags().StringVar(&f.subject, "subject", "", "subject for --scenario email (default: compact prompt first line)")
	cmd.Flags().StringVar(&f.effort, "effort", "", "run strength: default, quick (the fast model), light (the strong model at low effort), or pro")
	cmd.Flags().StringVar(&f.brainRef, "brain-ref", "", "run against a non-main PROJECT brain ref (e.g. dev/refund-rework) — a test run")
	cmd.Flags().StringVar(&f.tenantBrainRef, "tenant-brain-ref", "", "mount a non-main ref of the run's TENANT brain at /tenant (e.g. dev/heyo-kampjaar) — a test run; tenant-scoped runs only")
	cmd.Flags().StringArrayVar(&f.mirrorRefs, "mirror-ref", nil, "mount <repo>=<ref> (dev/* branch or SHA) of a source mirror for this run only — a test run; repeatable")
	cmd.Flags().StringVar(&f.session, "session", "", "session id to thread the run onto")
	cmd.Flags().StringVar(&f.principalKind, "principal-kind", "", "principal kind to scope the run's data (e.g. kampadmin_person); requires --principal-id")
	cmd.Flags().StringVar(&f.principalID, "principal-id", "", "principal external id (the asserted identity); requires --principal-kind")
	cmd.Flags().StringVar(&f.assertedBy, "asserted-by", "", "who asserted the principal (default server-side); requires the --principal-kind/--principal-id pair")
	cmd.Flags().StringVar(&f.assurance, "assurance", "", "assurance level of the principal assertion (default server-side); requires the --principal-kind/--principal-id pair")
	cmd.Flags().StringArrayVar(&f.filePaths, "file", nil, "attach a local file to the synthetic run (repeatable; max 4 files, 5 MiB each, 15 MiB total)")
	cmd.Flags().StringArrayVar(&f.attachPaths, "attach", nil, "deprecated alias for --file")
	_ = cmd.Flags().MarkDeprecated("attach", "use --file instead")
	cmd.Flags().BoolVar(&f.simulation, "simulation", false, "dress rehearsal: real brain + grounding, but no action executes, no journal commit and nothing is placed in a mailbox (attachments are refused)")
	cmd.Flags().StringVar(&f.mailbox, "mailbox", "", "with --simulation --scenario email: replay this watched mailbox's contract (id, slug or address; default: the scope's single processing mailbox)")
	cmd.Flags().BoolVar(&f.economy, "economy", false, "economy speed for long or batch work (simulations, bulk tests): a few minutes slower, for runs nobody waits on; default is standard speed. Ignored on chat replays")
	cmd.Flags().BoolVar(&f.noWait, "no-wait", false, "submit and print the run_id immediately, without waiting")
	cmd.Flags().StringArrayVar(&f.credentialEnv, "credential-env", nil, "send the local env var NAME as run credential NAME (the value never touches argv); repeatable")
	cmd.Flags().BoolVar(&f.dryScope, "dry-scope", false, "resolve and print the principal scope this run WOULD get, without running the agent (no LLM spend)")
	cmd.Flags().StringSliceVar(&f.replayRuns, "replay-run", nil, "rerun a stored email run or chat turn (run id or run link) as a side-effect-free test run on live data; see the help above. Repeat or comma-separate for a batch (with --no-wait)")
	cmd.Flags().IntVar(&f.reps, "reps", 1, "with --replay-run --no-wait: submit each replay this many times (repeated replays measure run-to-run variance)")
	cmd.Flags().StringVar(&f.replayChatRun, "replay-chat-run", "", "older chat-only spelling of --replay-run")
	cmd.Flags().DurationVar(&f.timeout, "timeout", 5*time.Minute, "max time to wait for a terminal status")
	return cmd
}

func (f *askFlags) replaying() bool {
	return len(f.replayRuns) > 0 || strings.TrimSpace(f.replayChatRun) != ""
}

// askSpeed maps --economy onto the run's `speed` request; "" leaves the server default (standard).
func askSpeed(economy bool) string {
	if economy {
		return "economy"
	}
	return ""
}

// askReplayConflicts are the flags a replay refuses: the turn's identity, framing and session are
// the stored ones, so each would silently mean something else.
var askReplayConflicts = []string{"mailbox", "principal-kind", "principal-id", "asserted-by", "assurance", "file", "attach", "scenario", "from", "subject", "session"}

// runAskReplay is `rp ask --replay-chat-run`: replay a stored chat turn as a simulation, then wait and
// print the chat answer like a raw ask. --simulation is implied (accepted, never needed).
func runAskReplay(e *env, cmd *cobra.Command, f *askFlags, args []string, jsonMode bool) error {
	flag, value := "replay-run", ""
	if len(f.replayRuns) > 0 {
		value = f.replayRuns[0]
	}
	if strings.TrimSpace(f.replayChatRun) != "" {
		if len(f.replayRuns) > 0 {
			return fmt.Errorf("--replay-run and --replay-chat-run cannot be combined")
		}
		flag, value = "replay-chat-run", f.replayChatRun
	}
	batch := len(f.replayRuns) > 1 || f.reps != 1
	switch {
	case f.reps < 1 || f.reps > maxReplayBatch:
		return fmt.Errorf("--reps must be 1-%d", maxReplayBatch)
	case batch && flag == "replay-chat-run":
		return fmt.Errorf("a batch replay takes --replay-run, not --replay-chat-run")
	case batch && !f.noWait:
		return fmt.Errorf("a batch replay (several --replay-run ids or --reps > 1) submits only: add --no-wait, then wait with `rp run wait <ids>`")
	case batch && f.dryScope:
		return fmt.Errorf("--dry-scope takes one --replay-run")
	case batch && len(args) == 1 && len(f.replayRuns) > 1:
		return fmt.Errorf("a question override takes one --replay-run")
	case len(f.replayRuns)*f.reps > maxReplayBatch:
		return fmt.Errorf("a batch replay submits at most %d runs (ids × reps)", maxReplayBatch)
	}
	for _, name := range askReplayConflicts {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s cannot be combined with --%s: the replay keeps the original run's principal, framing and conversation", name, flag)
		}
	}
	// A batch resolves each id itself, per row: one bad id must not abort the others.
	var target shareTarget
	if !batch {
		var err error
		if target, err = parseRunTarget(value, ""); err != nil {
			return fmt.Errorf("--%s: %w", flag, err)
		}
	}
	effort, err := normalizeAskEffort(f.effort, cmd.Flags().Changed("effort"))
	if err != nil {
		return err
	}
	mirrorRefs, err := parseMirrorRefs(f.mirrorRefs)
	if err != nil {
		return err
	}
	var override string
	if len(args) == 1 {
		override = args[0]
	}
	credentials, err := credentialsFromEnv(f.credentialEnv)
	if err != nil {
		return err
	}
	c, err := e.newClient()
	if err != nil {
		return err
	}
	// The original is read first: it resolves a short id, fails fast on a run the caller cannot see, and is
	// the baseline of the comparison printed after the replay.
	var orig *client.RunDetail
	if !f.dryScope && !batch {
		if orig, err = c.Run(e.ctx(), target.runID, e.scopeProject(), e.scopeTenant()); err != nil {
			return err
		}
		target.runID = orig.RunID
	}
	req := client.SubmitRequest{
		Prompt:          override,
		Tenant:          e.scopeTenant(),
		BrainRef:        f.brainRef,
		TenantBrainRef:  f.tenantBrainRef,
		MirrorRefs:      mirrorRefs,
		Simulation:      true,
		ReasoningEffort: effort,
		Speed:           askSpeed(f.economy),
		Credentials:     credentials,
		Project:         e.scopeProject(),
	}
	if batch {
		return submitReplayBatch(e, c, req, f.replayRuns, f.reps, jsonMode)
	}
	if flag == "replay-chat-run" {
		req.ReplayChatRun = target.runID
	} else {
		req.ReplayRun = target.runID
	}
	if f.dryScope {
		preview, raw, err := c.DryScope(e.ctx(), req)
		if err != nil {
			return err
		}
		if jsonMode {
			return e.renderJSONInline(raw)
		}
		render.AskDryScope(e.out, preview)
		return nil
	}
	sub, raw, err := c.Submit(e.ctx(), req)
	if err != nil {
		return err
	}
	if f.noWait {
		if jsonMode {
			return e.renderJSONInline(raw)
		}
		_, _ = fmt.Fprintln(e.out, sub.RunID)
		_, _ = fmt.Fprintf(e.err, "submitted — poll with: rp run show %s\n", sub.RunID)
		return nil
	}
	detail, err := waitForRun(e, c, sub, f.timeout)
	if err != nil {
		return err
	}
	if jsonMode {
		_, raw, err := c.RunWithRaw(e.ctx(), detail.RunID, e.scopeProject(), e.scopeTenant())
		if err != nil {
			return err
		}
		return e.renderJSONInline(raw)
	}
	if detail.Scenario == "email" {
		full, _ := c.Full(e.ctx(), detail.RunID, e.scopeProject(), e.scopeTenant())
		render.AskEmail(e.out, detail, full)
	} else {
		render.AskRaw(e.out, detail)
	}
	render.ReplayCompare(e.out, orig, detail)
	return nil
}

// parseMirrorRefs turns repeated --mirror-ref <repo>=<ref> values into the mirror_refs wire map. Shape
// only (both halves non-empty, one ref per repo): whether the repo is configured and the ref exists is the
// server's call (400 BAD_MIRROR_REF, or a failed run for a ref missing on origin).
func parseMirrorRefs(vals []string) (map[string]string, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(vals))
	for _, v := range vals {
		repo, ref, ok := strings.Cut(v, "=")
		repo, ref = strings.TrimSpace(repo), strings.TrimSpace(ref)
		if !ok || repo == "" || ref == "" || strings.Contains(ref, "=") {
			return nil, fmt.Errorf("--mirror-ref %q: want <repo>=<ref> (e.g. app=dev/my-branch)", v)
		}
		if _, dup := out[repo]; dup {
			return nil, fmt.Errorf("--mirror-ref: repo %q given more than once", repo)
		}
		out[repo] = ref
	}
	return out, nil
}

// principalFromFlags validates the principal flag group and builds the optional principal. --principal-kind
// and --principal-id are a pair (both or neither — a lone half is a scoping mistake, so error rather
// than silently under- or over-scope). --asserted-by/--assurance are refinements meaningless without
// the pair. Returns nil when no principal flags were given (the dormant default). asserted_by/assurance
// stay omitempty so the server applies its own defaults. Shared by `rp ask` and the `rp dev console`
// verbs (which pass no asserted_by/assurance), so a principal is validated identically everywhere.
func principalFromFlags(principalKind, principalID, assertedByFlag, assuranceFlag string) (*client.Principal, error) {
	kind := strings.TrimSpace(principalKind)
	id := strings.TrimSpace(principalID)
	assertedBy := strings.TrimSpace(assertedByFlag)
	assurance := strings.TrimSpace(assuranceFlag)

	if (kind == "") != (id == "") {
		return nil, fmt.Errorf("--principal-kind and --principal-id must be provided together (both or neither)")
	}
	if kind == "" {
		if assertedBy != "" || assurance != "" {
			return nil, fmt.Errorf("--asserted-by/--assurance require --principal-kind and --principal-id")
		}
		return nil, nil
	}
	return &client.Principal{
		Kind:       kind,
		ExternalID: id,
		AssertedBy: assertedBy,
		Assurance:  assurance,
	}, nil
}

func normalizeAskEffort(v string, set bool) (string, error) {
	if !set {
		return "", nil
	}
	switch effort := strings.TrimSpace(v); effort {
	case "default", "quick", "light", "pro", "max":
		return effort, nil
	default:
		return "", fmt.Errorf("invalid --effort %q (want default, quick, light, pro, or max)", effort)
	}
}

func normalizeAskScenario(v string) (string, error) {
	switch scenario := strings.TrimSpace(strings.ToLower(v)); scenario {
	case "", "email":
		return "email", nil
	case "raw":
		return "raw", nil
	default:
		return "", fmt.Errorf("invalid --scenario %q (want email or raw)", scenario)
	}
}

func askEmailFields(scenario, prompt, from, subject string, fromSet, subjectSet bool) (string, string) {
	if scenario != "email" {
		if fromSet {
			from = strings.TrimSpace(from)
		} else {
			from = ""
		}
		if subjectSet {
			subject = strings.TrimSpace(subject)
		} else {
			subject = ""
		}
		return from, subject
	}
	sender := strings.TrimSpace(from)
	if sender == "" {
		sender = defaultAskFrom
	}
	subj := strings.TrimSpace(subject)
	if subj == "" {
		subj = compactAskSubject(prompt)
	}
	return sender, subj
}

func compactAskSubject(prompt string) string {
	line := strings.TrimSpace(prompt)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	line = strings.Join(strings.Fields(line), " ")
	if line == "" {
		return "rp ask"
	}
	r := []rune(line)
	if len(r) > 80 {
		line = strings.TrimRight(string(r[:80]), " ") + "..."
	}
	return line
}

// Attachment caps mirrored from the server's shared attachfile limits. The server stays the
// authoritative gate; checking here fails fast and locally instead of after a multi-MiB upload.
const (
	maxAskAttachments    = 4
	maxAskAttachBytes    = 5 << 20
	maxAskAttachAllBytes = 15 << 20
)

func readAskAttachments(paths []string) ([]client.Attachment, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > maxAskAttachments {
		return nil, fmt.Errorf("too many --file attachments: %d (max %d per ask)", len(paths), maxAskAttachments)
	}
	var total int64
	out := make([]client.Attachment, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			return nil, fmt.Errorf("--file path is empty")
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("resolve attachment path %q: %w", p, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("read attachment %q: %w", p, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("attachment %q is a directory", p)
		}
		// Stat-first so an oversized file is rejected without reading it into memory.
		if info.Size() > maxAskAttachBytes {
			return nil, fmt.Errorf("attachment %q is %d bytes, over the %d MiB per-file cap", p, info.Size(), maxAskAttachBytes>>20)
		}
		total += info.Size()
		if total > maxAskAttachAllBytes {
			return nil, fmt.Errorf("attachments exceed the %d MiB total cap for one ask (%d bytes at %q)", maxAskAttachAllBytes>>20, total, p)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("read attachment %q: %w", p, err)
		}
		out = append(out, client.Attachment{
			Filename:      filepath.Base(abs),
			MimeType:      detectAskAttachmentType(abs, data),
			SizeBytes:     int64(len(data)),
			ContentBase64: base64.StdEncoding.EncodeToString(data),
		})
	}
	return out, nil
}

func detectAskAttachmentType(path string, data []byte) string {
	if ext := strings.ToLower(filepath.Ext(path)); ext != "" {
		if typ := mime.TypeByExtension(ext); typ != "" {
			return typ
		}
	}
	if len(data) > 0 {
		if len(data) > 512 {
			data = data[:512]
		}
		return http.DetectContentType(data)
	}
	return "application/octet-stream"
}

// waitForRun polls /runs/{id} until the run reaches a terminal status or the timeout elapses, printing
// a terse live status line on a TTY (to stderr, so it never pollutes piped/JSON stdout). The interval
// is the server's poll_after_ms hint, with a sane floor/default.
func waitForRun(e *env, c *client.Client, sub *client.SubmitResponse, timeout time.Duration) (*client.RunDetail, error) {
	interval := time.Duration(sub.PollAfterMs) * time.Millisecond
	if interval <= 0 {
		interval = time.Second
	}
	ctx, cancel := context.WithTimeout(e.ctx(), timeout)
	defer cancel()

	showProgress := render.IsTerminal(e.err)
	for {
		detail, err := c.Run(ctx, sub.RunID, e.scopeProject(), e.scopeTenant())
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return nil, fmt.Errorf("timed out after %s waiting for run %s", timeout, sub.RunID)
			}
			return nil, err
		}
		if isTerminalStatus(detail.Status) {
			if showProgress {
				_, _ = fmt.Fprintf(e.err, "\r\033[K") // clear the progress line before the summary prints
			}
			return detail, nil
		}
		if showProgress {
			_, _ = fmt.Fprintf(e.err, "\r\033[K%s … %s", sub.RunID, detail.Status)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			if showProgress {
				_, _ = fmt.Fprintf(e.err, "\r\033[K")
			}
			return nil, fmt.Errorf("timed out after %s waiting for run %s (last status: %s)", timeout, sub.RunID, detail.Status)
		case <-timer.C:
		}
	}
}

// isTerminalStatus reports whether a run status is final. The server's in-progress states are
// queued/running; treating "everything else non-empty" as terminal means a new terminal state (e.g.
// failed, cancelled) ends the wait rather than hanging until timeout.
func isTerminalStatus(s string) bool {
	switch s {
	case "", "queued", "running", "pending":
		return false
	default:
		return true
	}
}

// credentialsFromEnv reads each --credential-env NAME from the local environment, so a token reaches the
// request body without ever sitting in argv or shell history. The server owns the claim rules.
func credentialsFromEnv(names []string) (map[string]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		v, ok := os.LookupEnv(name)
		if !ok || v == "" {
			return nil, fmt.Errorf("--credential-env %s: the environment variable is not set", name)
		}
		out[name] = v
	}
	return out, nil
}
