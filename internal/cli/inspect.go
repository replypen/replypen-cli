// inspect.go is the one entry point for "someone pasted a ReplyPen link": it dispatches a run link to
// the `run debug` artifacts and a chat link (share link, bare share token, or the address bar of a
// dashboard chat, see inspect_chat.go) to the `run session` ones, then prints a fixed key: value block
// an agent or router can parse without opening a file or the HTML page.
//
// Its stdout is placement evidence a router acts on, so three rules are stricter than the sibling verbs:
// it always writes files (never auto-JSON on a captured stdout), it reads only from a ReplyPen host (a
// pasted link on another host could invent a project), and no error echoes the link's token.
package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/config"
)

func newRunInspectCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <replypen-link|share-token>",
		Short: "Read any pasted ReplyPen link: names its project, writes an index + full dump",
		Long: "One command for a pasted ReplyPen link. A run link (https://app.replypen.com/runs/<id>?t=<token>) " +
			"and a chat share link (https://app.replypen.com/s/<token>, or the bare token) need no login: the " +
			"link is the credential. A dashboard chat copied from the address bar " +
			"(https://app.replypen.com/projects/<project>[/tenants/<tenant>]/chat?thread=<id>) is read with " +
			"your own `rp auth login`, only in the project the link names. Each is written to " +
			".replypen/debug/ as an index to read first and a full file (chats: every message in order, " +
			"cards included); stdout gets `kind`, `project`, `tenant`, `index`, `full` lines from server " +
			"fields only (for a dashboard chat, project and tenant come from the link the server accepted). " +
			"Never open the link's HTML page instead. Only ReplyPen hosts " +
			"(or your configured base URL) are read. A local dump outlives a revoked link; .replypen/ holds " +
			"customer data, never commit it.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			arg := strings.TrimSpace(args[0])
			return redactLink(runInspect(e, arg), arg)
		},
	}
}

func runInspect(e *env, arg string) error {
	if looksLikeURL(arg) {
		u, err := url.Parse(arg)
		if err != nil {
			return errors.New("not a usable ReplyPen link")
		}
		if !e.trustedOrigin(origin(u)) {
			return fmt.Errorf("%s is not a ReplyPen host; rp run inspect reads only app.replypen.com, "+
				"staging.replypen.com or your configured base URL (--base-url / RC_BASE_URL)", u.Host)
		}
		if segs := pathSegments(u); len(segs) == 2 && segs[0] == "runs" {
			return inspectRun(e, arg)
		}
		if target, ok, err := parseDashboardChat(u); err != nil {
			return err
		} else if ok {
			return inspectDashboardChat(e, target)
		}
	}
	target, err := parseSessionTarget(arg, "")
	if err != nil {
		return errors.New("not a ReplyPen link: rp run inspect reads run links (/runs/<id>?t=…), chat share links (/s/<token>) and dashboard chats (/projects/<project>/chat?thread=<id>)")
	}
	res, err := writeSession(e, e.newShareClient(target), target.token, false)
	if err != nil {
		return withSessionAccessHint(err)
	}
	if err := placementKnown(res.session.Project); err != nil {
		return err
	}
	printPlacement(e, "chat-session", res.session.Project, res.session.Tenant, res.index, res.full)
	_, _ = fmt.Fprintf(e.out, "session: %s\nmessages: %d\nruns: %d\n", res.slug, res.messages, len(res.session.Runs))
	return nil
}

func inspectRun(e *env, link string) error {
	target, err := parseRunTarget(link, "")
	if err != nil {
		return errors.New("not a usable run link")
	}
	if !target.shared() {
		return errors.New("run link without its ?t= token: paste the full link as it was shared")
	}
	full, raw, err := fetchRunTrace(e, target)
	if err != nil {
		return withRunAccessHint(err)
	}
	if err := placementKnown(full.Run.Project); err != nil {
		return err
	}
	outDir := e.outDir
	if outDir == "" {
		outDir = defaultDebugDir
	}
	index, jsonl, err := writeRunDebugFiles(full, raw, outDir)
	if err != nil {
		return err
	}
	printPlacement(e, "run", full.Run.Project, full.Run.Tenant, index, jsonl)
	_, _ = fmt.Fprintf(e.out, "run: %s\nstatus: %s\n", full.Run.RunID, full.Run.Status)
	return nil
}

// placementKnown stops instead of printing `project: ?`: a router must not guess an owner.
func placementKnown(project string) error {
	if strings.TrimSpace(project) == "" {
		return errors.New("the server did not name the project (an older ReplyPen?): placement unknown; the dump was still written to .replypen/debug/")
	}
	return nil
}

// trustedOrigin: the ReplyPen deployments, or the base URL this machine is explicitly configured for.
func (e *env) trustedOrigin(o string) bool {
	for _, base := range []string{config.DefaultBaseURL, config.LegacyBaseURL, config.StagingBaseURL, e.baseURLOvr} {
		if base != "" && strings.EqualFold(strings.TrimRight(base, "/"), o) {
			return true
		}
	}
	if res, err := e.loadConfig(); err == nil && res.BaseURL != "" {
		return strings.EqualFold(strings.TrimRight(res.BaseURL, "/"), o)
	}
	return false
}

// redactLink keeps the link's credential out of every error the CLI renders. The renderers read some
// fields directly (APIError.Path/Message, the transport's wrapped url.Error), so those are scrubbed in
// place as well as the top-level text.
func redactLink(err error, arg string) error {
	if err == nil {
		return nil
	}
	secrets := linkSecrets(arg)
	scrub := func(s string) string {
		for _, secret := range secrets {
			s = strings.ReplaceAll(s, secret, "<token>")
		}
		return s
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		apiErr.Path, apiErr.Message, apiErr.Hint, apiErr.Docs = scrub(apiErr.Path), scrub(apiErr.Message), scrub(apiErr.Hint), scrub(apiErr.Docs)
		for i := range apiErr.Fields {
			apiErr.Fields[i].Message = scrub(apiErr.Fields[i].Message)
		}
	}
	var transport *client.TransportError
	if errors.As(err, &transport) && transport.Err != nil {
		if msg := transport.Err.Error(); scrub(msg) != msg {
			transport.Err = errors.New(scrub(msg))
		}
	}
	if msg := err.Error(); scrub(msg) != msg {
		return &redactedError{msg: scrub(msg), err: err}
	}
	return err
}

// redactedError swaps only the text: exit code, API error and hint still unwrap from err.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// linkSecrets is the token exactly as the request sends it (the same parsers, so the same trimming) plus
// its escaped spellings, and the raw argument when it does not parse.
func linkSecrets(arg string) []string {
	var token string
	if t, err := parseRunTarget(arg, ""); err == nil && t.token != "" {
		token = t.token
	} else if t, err := parseSessionTarget(arg, ""); err == nil && t.token != "" {
		token = t.token
	}
	if token == "" {
		return []string{arg}
	}
	out := []string{token}
	for _, alt := range []string{url.QueryEscape(token), url.PathEscape(token)} {
		if alt != token {
			out = append(out, alt)
		}
	}
	return out
}

// printPlacement is the fixed head of the stdout block: server fields only, never conversation text.
func printPlacement(e *env, kind, project, tenant, index, full string) {
	_, _ = fmt.Fprintf(e.out, "kind: %s\nproject: %s\n", kind, project)
	if tenant != "" {
		_, _ = fmt.Fprintf(e.out, "tenant: %s\n", tenant)
	}
	_, _ = fmt.Fprintf(e.out, "index: %s\nfull: %s\n", index, full)
}
