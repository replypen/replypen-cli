// inspect_chat.go reads a dashboard chat someone copied from the address bar. Unlike the other links
// `rp run inspect` takes, this one is no credential: it names a project and a conversation, and the
// reader's own login decides whether it opens.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/config"
)

type dashboardChat struct {
	origin, project, tenant, session string
}

var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

const dashboardChatHint = "a dashboard chat opens only with a login that may read its project: run `rp auth login`, " +
	"or ask the sender for a share link (Share in the chat) and pass that instead"

// parseDashboardChat recognises /projects/{p}[/tenants/{t}][/mailboxes/{m}|/learning]/chat?thread=<id>.
// ok=false means "not a dashboard chat page"; an error means it is one, but names no conversation.
func parseDashboardChat(u *url.URL) (dashboardChat, bool, error) {
	segs := pathSegments(u)
	for i := range segs {
		s, err := url.PathUnescape(segs[i])
		if err != nil {
			return dashboardChat{}, false, nil
		}
		segs[i] = s
	}
	if len(segs) < 3 || segs[0] != "projects" || segs[1] == "" || segs[len(segs)-1] != "chat" {
		return dashboardChat{}, false, nil
	}
	t := dashboardChat{origin: origin(u), project: segs[1]}
	middle := segs[2 : len(segs)-1]
	if len(middle) >= 2 && middle[0] == "tenants" {
		t.tenant, middle = middle[1], middle[2:]
	}
	if len(middle) == 2 && middle[0] == "mailboxes" || len(middle) == 1 && middle[0] == "learning" {
		middle = nil
	}
	if len(middle) != 0 {
		return dashboardChat{}, false, nil
	}
	t.session = strings.TrimSpace(u.Query().Get("thread"))
	if !sessionIDRe.MatchString(t.session) {
		return dashboardChat{}, true, errors.New("this chat link names no conversation: open the conversation first, " +
			"then copy the address (it ends in ?thread=<id>). To find one: rp run sessions --project " + t.project)
	}
	return t, true, nil
}

func inspectDashboardChat(e *env, t dashboardChat) error {
	if e.project != "" && !strings.EqualFold(e.project, t.project) {
		return fmt.Errorf("--project %s contradicts the link, which names project %s: drop the flag", e.project, t.project)
	}
	// The login's token goes only to the host it was issued for, never to the host the link names.
	base := e.baseURLOvr
	if base == "" {
		cfg, err := e.loadConfig()
		if err != nil {
			return err
		}
		base = cfg.BaseURL
	}
	if !sameHostOrLegacy(base, t.origin) {
		return fmt.Errorf("the link is on %s but your login is for %s: rerun with REPLYPEN_BASE_URL=%s", t.origin, base, t.origin)
	}
	// The link replaces any ambient scope (RC_PROJECT, RC_TENANT, a brain checkout) before the client resolves it.
	e.project, e.tenant, e.scope = t.project, t.tenant, scopeSelectorProject
	if t.tenant != "" {
		e.scope = scopeSelectorTenant
	}
	c, err := e.newClient()
	if err != nil {
		return withHint(err, hintIfDenied(err, dashboardChatHint))
	}
	tr, raw, err := c.SessionTranscript(e.ctx(), t.project, t.tenant, t.session)
	if err != nil {
		return withHint(err, hintIfDenied(err, dashboardChatHint))
	}
	trace, _, err := c.ThreadTrace(e.ctx(), t.session, t.project, t.tenant)
	if err != nil {
		return withHint(err, hintIfDenied(err, dashboardChatHint))
	}
	var meta struct {
		Session struct {
			ID    string `json:"session_id"`
			Title string `json:"title"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("decode session: %w", err)
	}
	if !strings.EqualFold(meta.Session.ID, t.session) {
		return &client.APIError{Status: http.StatusNotFound, Code: "UNKNOWN_SESSION", Message: "the server returned no such conversation"}
	}
	res, err := writeSessionFiles(e,
		&client.SharedSession{ThreadTrace: *trace, SessionID: meta.Session.ID, Title: meta.Session.Title, Project: t.project, Tenant: t.tenant, LoginRead: true},
		&client.SharedTranscript{Title: meta.Session.Title, Messages: tr.Messages}, meta.Session.ID)
	if err != nil {
		return err
	}
	printPlacement(e, "chat-session", t.project, t.tenant, res.index, res.full)
	_, _ = fmt.Fprintf(e.out, "session: %s\nmessages: %d\nruns: %d\n", res.slug, res.messages, len(trace.Runs))
	return nil
}

// sameHostOrLegacy treats the renamed production host as one with the current one.
func sameHostOrLegacy(base, linkOrigin string) bool {
	canon := func(s string) string {
		s = strings.TrimRight(s, "/")
		if strings.EqualFold(s, config.LegacyBaseURL) {
			return config.DefaultBaseURL
		}
		return s
	}
	return strings.EqualFold(canon(base), canon(linkOrigin))
}
