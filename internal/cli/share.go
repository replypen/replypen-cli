// share.go is the account-less seam: a developer pastes a run link
// (https://app.replypen.com/runs/<id>?t=<tok>) or a chat share link (https://app.replypen.com/s/<tok>)
// and gets the same artifacts a logged-in user gets. The token in the link IS the credential, so this
// path deliberately bypasses the whole credential ladder — no profile, no token store, no config.Load
// requirement. Everything downstream (debugdump, render) is the same code the bearer path runs.
package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/config"
	"github.com/replypen/replypen-cli/internal/debugdump"
	"github.com/replypen/replypen-cli/internal/render"
)

const shareTokenFlag = "share-token"

// The backquoted word is cobra's placeholder name for the flag value — keep exactly one.
const shareTokenHelp = "share `token` from a run/share link's ?t= parameter; with it no login is needed"

// shareTarget is a parsed run link. Token empty ⇒ the ordinary bearer path. Origin is set only by a
// pasted URL: the link's own host is authoritative, since the token is only valid there.
type shareTarget struct {
	runID  string
	token  string
	origin string
}

func (t shareTarget) shared() bool { return t.token != "" }

// parseRunTarget accepts a bare run id or a full run URL. An explicit --share-token wins over one
// embedded in the URL (the flag is the later, more deliberate statement).
func parseRunTarget(arg, flagToken string) (shareTarget, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return shareTarget{}, fmt.Errorf("expected a run id or a run link like https://app.replypen.com/runs/<id>?t=<token>")
	}
	if !looksLikeURL(arg) {
		return shareTarget{runID: normalizeRunID(arg), token: strings.TrimSpace(flagToken)}, nil
	}
	u, err := url.Parse(arg)
	if err != nil {
		return shareTarget{}, fmt.Errorf("not a usable run link %q: %w", arg, err)
	}
	segs := pathSegments(u)
	if len(segs) == 2 && segs[0] == "s" {
		return shareTarget{}, fmt.Errorf("%s is a shared chat session link — use `rp run session %s`", arg, arg)
	}
	if _, ok, _ := parseDashboardChat(u); ok {
		return shareTarget{}, fmt.Errorf("%s is a dashboard chat: read it with `rp run inspect '%s'`", arg, arg)
	}
	if len(segs) != 2 || segs[0] != "runs" || segs[1] == "" {
		return shareTarget{}, fmt.Errorf("not a run link: %s (expected https://<host>/runs/<id>?t=<token>)", arg)
	}
	token := strings.TrimSpace(flagToken)
	if token == "" {
		token = strings.TrimSpace(u.Query().Get("t"))
	}
	return shareTarget{runID: segs[1], token: token, origin: origin(u)}, nil
}

// parseSessionTarget accepts a chat share URL or a bare share token.
func parseSessionTarget(arg, flagToken string) (shareTarget, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return shareTarget{}, fmt.Errorf("expected a share link like https://app.replypen.com/s/<token>, or the token itself")
	}
	if !looksLikeURL(arg) {
		token := strings.TrimSpace(flagToken)
		if token == "" {
			token = arg
		}
		return shareTarget{token: token}, nil
	}
	u, err := url.Parse(arg)
	if err != nil {
		return shareTarget{}, fmt.Errorf("not a usable share link %q: %w", arg, err)
	}
	segs := pathSegments(u)
	if len(segs) == 2 && segs[0] == "runs" {
		return shareTarget{}, fmt.Errorf("%s is a run link — use `rp run debug %s`", arg, arg)
	}
	if len(segs) != 2 || segs[0] != "s" || segs[1] == "" {
		return shareTarget{}, fmt.Errorf("not a share link: %s (expected https://<host>/s/<token>)", arg)
	}
	token := strings.TrimSpace(flagToken)
	if token == "" {
		// The page advertises /s/<token>.md as its agent twin; a base64url token never contains a dot.
		token = strings.TrimSuffix(segs[1], ".md")
	}
	return shareTarget{token: token, origin: origin(u)}, nil
}

func looksLikeURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

func pathSegments(u *url.URL) []string {
	return strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
}

// runShareHint is the self-heal line for a run a caller cannot read: an agent that has the share link
// somewhere in its context can retry without a login. Every denial gets it — the account-less
// endpoints answer a uniform 404 by design, so we never probe the server to find out which case it is.
const runShareHint = "this run is not visible to your login (or you are not logged in). " +
	"If you were sent a link like https://app.replypen.com/runs/<id>?t=<token>, rerun with the full link, " +
	"or add --share-token <token>. Chat links (https://app.replypen.com/s/<token>) → rp run session '<link>'"

// sessionShareHint: a chat share token is only usable as the whole link the sender pasted.
const sessionShareHint = "this chat session is not readable with that token (expired, revoked, or truncated). " +
	"Use the full link exactly as it was shared with you: rp run session 'https://app.replypen.com/s/<token>'"

// withRunAccessHint tags the denials a share link can fix: no login at all (exitAuth) and the
// 401/403/404/UNKNOWN_RUN a logged-in member gets for a run outside their scope.
func withRunAccessHint(err error) error { return withHint(err, hintIfDenied(err, runShareHint)) }

// withSessionAccessHint is the same for a chat share token.
func withSessionAccessHint(err error) error {
	return withHint(err, hintIfDenied(err, sessionShareHint))
}

func hintIfDenied(err error, hint string) string {
	var ce *commandError
	if errors.As(err, &ce) && ce.code == exitAuth {
		return hint
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return hint
		}
	}
	return ""
}

// newShareClient builds a token-less client for the shared endpoints. config.Load is BEST-EFFORT on
// purpose: the reader may have no profile, no token store and no HOME at all — a link must still open.
func (e *env) newShareClient(t shareTarget) *client.Client {
	base := t.origin
	if base == "" {
		base = e.baseURLOvr
	}
	if base == "" {
		if res, err := e.loadConfig(); err == nil && res.BaseURL != "" {
			base = res.BaseURL
		} else {
			base = config.DefaultBaseURL
		}
	}
	return client.New(base, client.StaticToken(""))
}

// addShareTokenFlag wires --share-token onto a command that accepts a pasted link.
func addShareTokenFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, shareTokenFlag, "", shareTokenHelp)
}

// newRunSessionCmd writes ONE markdown file for a shared chat session: its transcript in reading order
// plus the runs behind it, each row carrying the `rp run debug` command that drills that run.
func newRunSessionCmd(e *env) *cobra.Command {
	var shareToken string
	cmd := &cobra.Command{
		Use:   "session <share-url|token>",
		Short: "Dump a shared chat session to an index + full markdown pair",
		Long: "Read a chat session someone shared with you — no login needed, the link is the credential. " +
			"Paste https://app.replypen.com/s/<token> (or just the token) and rp writes " +
			".replypen/debug/session-<session_id>.md (read first: project, runs with a ready-to-run " +
			"`rp run debug` command each, a bounded overview of the conversation) and session-<session_id>.full.md " +
			"(every message). For any pasted ReplyPen link prefer `rp run inspect`.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			target, err := parseSessionTarget(args[0], shareToken)
			if err != nil {
				return err
			}
			return withSessionAccessHint(runSession(e, e.newShareClient(target), target.token))
		},
	}
	addShareTokenFlag(cmd, &shareToken)
	return cmd
}

// runSession fetches the two shared-session feeds and writes the index + full artifacts, printing the
// index path (the files are the deliverable — like `rp run debug`, we don't summarize into stdout).
func runSession(e *env, c *client.Client, token string) error {
	res, err := writeSession(e, c, token, true)
	if err != nil || res == nil {
		return err
	}
	_, _ = fmt.Fprintln(e.out, res.index)
	_, _ = fmt.Fprintf(e.err, "session %s · project %s%s · %d message(s) · %d run(s) · read the index first\n",
		res.slug, orQ(res.session.Project), tenantSuffix(res.session.Tenant), res.messages, len(res.session.Runs))
	return nil
}

// sessionArtifacts is what writeSession produced; nil from writeSession means it already rendered JSON.
type sessionArtifacts struct {
	session     *client.SharedSession
	slug        string
	index, full string
	messages    int
}

// writeSession fetches and writes the pair. jsonAllowed=false (inspect) always writes files: a captured
// stdout auto-selects JSON, which would pour the transcript and run credentials into an agent log.
func writeSession(e *env, c *client.Client, token string, jsonAllowed bool) (*sessionArtifacts, error) {
	// Runs first: a dead/unknown token then fails with the API's UNKNOWN_SESSION envelope rather than
	// the /s/ page's HTML 404.
	session, runsRaw, err := c.SharedSessionRuns(e.ctx(), token)
	if err != nil {
		return nil, err
	}
	transcript, transcriptRaw, err := c.SharedTranscript(e.ctx(), token)
	if err != nil {
		return nil, err
	}
	slug := sessionSlug(session, token)
	if jsonAllowed && e.jsonOut() {
		return nil, e.renderJSON("session-"+slug, composeSessionJSON(transcriptRaw, runsRaw))
	}

	return writeSessionFiles(e, session, transcript, slug)
}

// writeSessionFiles writes the index + full pair for a conversation, however it was fetched.
func writeSessionFiles(e *env, session *client.SharedSession, transcript *client.SharedTranscript, slug string) (*sessionArtifacts, error) {
	outDir := e.outDir
	if outDir == "" {
		outDir = defaultDebugDir
	}
	if err := mkdirLocal(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create out dir %s: %w", outDir, err)
	}
	res := &sessionArtifacts{
		session: session, slug: slug, messages: len(transcript.Messages),
		index: filepath.Join(outDir, "session-"+slug+".md"),
		full:  filepath.Join(outDir, "session-"+slug+".full.md"),
	}
	var full, index bytes.Buffer
	render.SessionFull(&full, session, transcript)
	render.SessionIndex(&index, session, transcript, filepath.Base(res.full))
	if err := os.WriteFile(res.full, full.Bytes(), 0o600); err != nil {
		return nil, fmt.Errorf("write %s: %w", res.full, err)
	}
	if err := os.WriteFile(res.index, index.Bytes(), 0o600); err != nil {
		return nil, fmt.Errorf("write %s: %w", res.index, err)
	}
	return res, nil
}

func tenantSuffix(tenant string) string {
	if tenant == "" {
		return ""
	}
	return " · tenant " + tenant
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// sessionSlug names the artifacts by the session id when the server gave one; otherwise a hash of the
// token, never the token itself (a filename ends up in logs and chat; the token is the credential).
func sessionSlug(s *client.SharedSession, token string) string {
	if s != nil && debugdump.SafeName(s.SessionID) {
		return s.SessionID
	}
	sum := sha256.Sum256([]byte(token))
	return "tok-" + hex.EncodeToString(sum[:6])
}

// composeSessionJSON is the `-o json` shape: BOTH server bodies verbatim under named keys, so a
// consumer that wants the raw rows never has to re-request them.
func composeSessionJSON(transcript, runs json.RawMessage) json.RawMessage {
	if len(transcript) == 0 {
		transcript = json.RawMessage("null")
	}
	if len(runs) == 0 {
		runs = json.RawMessage("null")
	}
	var buf bytes.Buffer
	buf.WriteString(`{"transcript":`)
	buf.Write(transcript)
	buf.WriteString(`,"runs":`)
	buf.Write(runs)
	buf.WriteString(`}`)
	return buf.Bytes()
}
