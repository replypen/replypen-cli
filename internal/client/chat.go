package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func chatProjectPath(project, suffix string) string {
	if project == "" {
		return "/api/v1/chat" + suffix
	}
	return "/api/v1/projects/" + url.PathEscape(project) + "/chat" + suffix
}

func principalsPath(project string) string {
	if project == "" {
		return "/api/v1/principals"
	}
	return "/api/v1/projects/" + url.PathEscape(project) + "/principals"
}

// One named method per chat control-plane endpoint: the path, verb and body shape stay in this
// package, and each returns the verbatim body (plus a typed view where there is one) so a command
// fetches ONCE and picks the shape by output mode.

// ChatSettings fetches the project's chat config bag (GET /chat).
func (c *Client) ChatSettings(ctx context.Context, project string) (*Settings, json.RawMessage, error) {
	return fetchBoth[Settings](ctx, c, http.MethodGet, chatProjectPath(project, ""), nil)
}

// ChatSecretAction runs POST /chat/secret/{rotate|reveal} — the secret is returned once, in the clear.
func (c *Client) ChatSecretAction(ctx context.Context, project, action string) (*ChatSecretResponse, json.RawMessage, error) {
	return fetchBoth[ChatSecretResponse](ctx, c, http.MethodPost, chatProjectPath(project, "/secret/"+url.PathEscape(action)), map[string]any{})
}

// ChatSecretStatus fetches GET /chat/secret — where the signing secret comes from (dedicated vs the
// webhook fallback), never the secret itself. Raw only: the diagnostic bundle carries it verbatim.
func (c *Client) ChatSecretStatus(ctx context.Context, project string) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodGet, chatProjectPath(project, "/secret"), nil)
}

// ChatToken mints a five-minute embed token (POST /chat/token).
func (c *Client) ChatToken(ctx context.Context, project string, req ChatTokenRequest) (*ChatTokenResponse, json.RawMessage, error) {
	return fetchBoth[ChatTokenResponse](ctx, c, http.MethodPost, chatProjectPath(project, "/token"), req)
}

// ChatRejects fetches GET /chat/rejects?limit= — why recent turns were refused. Raw only: the reject
// rows are server-owned and the doctor bundle passes them through untouched.
func (c *Client) ChatRejects(ctx context.Context, project string, limit int) (json.RawMessage, error) {
	suffix := "/rejects"
	if limit > 0 {
		suffix += "?limit=" + strconv.Itoa(limit)
	}
	return c.raw(ctx, http.MethodGet, chatProjectPath(project, suffix), nil)
}

// ChatBrief streams the server-owned secret-free Markdown handoff.
func (c *Client) ChatBrief(ctx context.Context, project, tenant, target, locale, scheme string, out io.Writer) error {
	q := url.Values{}
	if tenant != "" {
		q.Set("tenant", tenant)
	}
	if target != "" {
		q.Set("target", target)
	}
	if locale != "" {
		q.Set("locale", locale)
	}
	if scheme != "" {
		q.Set("scheme", scheme)
	}
	path := chatProjectPath(project, "/brief")
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return c.Download(ctx, path, out)
}

// Principals fetches GET /principals — the project's principal manifest.
func (c *Client) Principals(ctx context.Context, project string) (*PrincipalManifest, json.RawMessage, error) {
	return fetchBoth[PrincipalManifest](ctx, c, http.MethodGet, principalsPath(project), nil)
}

// SetPrincipals replaces the manifest (PATCH /principals). The body is server-validated and freeform,
// so it rides through as given and the verbatim response comes back.
func (c *Client) SetPrincipals(ctx context.Context, project string, body map[string]any) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodPatch, principalsPath(project), body)
}

// ResolvePrincipal posts POST /principals/resolve — email (or pass-through external id) → the
// canonical principal external id.
func (c *Client) ResolvePrincipal(ctx context.Context, project string, req PrincipalResolveRequest) (*PrincipalResolveResponse, json.RawMessage, error) {
	return fetchBoth[PrincipalResolveResponse](ctx, c, http.MethodPost, principalsPath(project)+"/resolve", req)
}

func (c *Client) ProbeWidgetLoader(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/chat/widget/v1/loader.js", nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, &TransportError{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, nil
}

// ProbeHostPage fetches an integrator's page that mounts the chat and returns its Permissions-Policy
// header. A plain GET with NO bearer: the page is third-party, our token must never reach it.
func (c *Client) ProbeHostPage(ctx context.Context, pageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", errors.New("invalid page URL") // the parse error quotes the URL, query included
	}
	resp, err := (&http.Client{Timeout: c.http.Timeout}).Do(req)
	if err != nil {
		return "", &TransportError{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return strings.Join(resp.Header.Values("Permissions-Policy"), ", "), nil
}

func (c *Client) ChatOpen(ctx context.Context, project, origin, token string) (string, error) {
	path := "/chat/v1/session?project=" + url.QueryEscape(project)
	data, err := c.fetch(ctx, embedSpec(http.MethodPost, path, origin, token, []byte(`{}`)))
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode chat session: %w", err)
	}
	return out.SessionID, nil
}

func (c *Client) ChatSession(ctx context.Context, project, origin, token, sessionID string) (json.RawMessage, error) {
	path := "/chat/v1/session/" + url.PathEscape(sessionID) + "?view=1&project=" + url.QueryEscape(project)
	return c.fetch(ctx, embedSpec(http.MethodGet, path, origin, token, nil))
}

// ChatSessionMove POSTs one move the session view advertised on the embed plane: target is relative to
// the session (`actions/<id>/decision`), body is the move's own body.
func (c *Client) ChatSessionMove(ctx context.Context, project, origin, token, sessionID, target string, body map[string]any) (json.RawMessage, error) {
	raw, err := moveBody(body)
	if err != nil {
		return nil, err
	}
	path := "/chat/v1/session/" + url.PathEscape(sessionID) + "/" + target + "?project=" + url.QueryEscape(project)
	return c.fetch(ctx, embedSpec(http.MethodPost, path, origin, token, raw))
}

func moveBody(body map[string]any) ([]byte, error) {
	if len(body) == 0 {
		return nil, nil
	}
	return json.Marshal(body)
}

func (c *Client) ChatSend(ctx context.Context, project, origin, token, sessionID, messageID string, parts []map[string]any, out io.Writer) (ChatTurn, error) {
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "message": map[string]any{"id": messageID, "parts": parts}})
	if err != nil {
		return ChatTurn{}, err
	}
	path := "/chat/v1/message?project=" + url.QueryEscape(project)
	spec := embedSpec(http.MethodPost, path, origin, token, body)
	spec.accept = "text/event-stream"
	return c.streamChatTurn(ctx, spec, out)
}

// chatCardSuffix is the card route under a session, shared by both planes: card is the server's
// route segment (website-changes, actions, memories, …), passed through verbatim.
func chatCardSuffix(sessionID, card, cardID string) string {
	return "/session/" + url.PathEscape(sessionID) + "/" + url.PathEscape(card) + "/" + url.PathEscape(cardID)
}

// ChatCardStatus reads one card's current projection on the embed plane (what the widget polls).
func (c *Client) ChatCardStatus(ctx context.Context, project, origin, token, sessionID, card, cardID string) (json.RawMessage, error) {
	path := "/chat/v1" + chatCardSuffix(sessionID, card, cardID) + "?project=" + url.QueryEscape(project)
	return c.fetch(ctx, embedSpec(http.MethodGet, path, origin, token, nil))
}

// ChatCardDecide settles one card on the embed plane (POST …/decision {"outcome": …}); the server
// validates the outcome and returns the card's new projection.
func (c *Client) ChatCardDecide(ctx context.Context, project, origin, token, sessionID, card, cardID, outcome string) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]string{"outcome": outcome})
	if err != nil {
		return nil, err
	}
	path := "/chat/v1" + chatCardSuffix(sessionID, card, cardID) + "/decision?project=" + url.QueryEscape(project)
	return c.fetch(ctx, embedSpec(http.MethodPost, path, origin, token, body))
}

// dashboardChatPath is the bearer mount of the member chat surface (both lanes): the project tree,
// tenant-nested when the scope names one. Same SSE frames and session shapes as the embed plane.
func dashboardChatPath(project, tenant, suffix string) string {
	path := "/api/v1/projects/" + url.PathEscape(project)
	if tenant != "" {
		path += "/tenants/" + url.PathEscape(tenant)
	}
	return path + "/chat/dashboard" + suffix
}

// DashboardChatOpen opens a dashboard conversation in a lane (flavor "data"|"setup") with the OAuth
// bearer; tier "" inherits the member's last pick.
func (c *Client) DashboardChatOpen(ctx context.Context, project, tenant, flavor, tier string) (string, error) {
	body, err := json.Marshal(map[string]string{"flavor": flavor, "tier": tier})
	if err != nil {
		return "", err
	}
	return c.dashboardChatOpen(ctx, sendSpec{method: http.MethodPost, path: dashboardChatPath(project, tenant, "/session"), body: body})
}

// DashboardChatOpenIntent opens a seeded "Set up & improve" conversation (chat/new?intent=… without the
// browser): intent names the catalog entry, params its own validated inputs (integration=<key>,
// action=<slug>).
func (c *Client) DashboardChatOpenIntent(ctx context.Context, project, tenant, intent string, params url.Values) (string, error) {
	q := url.Values{"intent": {intent}}
	for k, vs := range params {
		q[k] = vs
	}
	return c.dashboardChatOpen(ctx, sendSpec{method: http.MethodPost, path: dashboardChatPath(project, tenant, "/session/intent") + "?" + q.Encode()})
}

func (c *Client) dashboardChatOpen(ctx context.Context, spec sendSpec) (string, error) {
	data, err := c.fetch(ctx, spec)
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode dashboard chat session: %w", err)
	}
	return out.SessionID, nil
}

// DashboardChatSession re-reads a dashboard conversation's persisted transcript plus its view (open
// question set, cards and their moves).
func (c *Client) DashboardChatSession(ctx context.Context, project, tenant, sessionID string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodGet, path: dashboardChatPath(project, tenant, "/session/"+url.PathEscape(sessionID)) + "?view=1"})
}

// DashboardChatSessionMove is ChatSessionMove on the dashboard plane over the OAuth bearer.
func (c *Client) DashboardChatSessionMove(ctx context.Context, project, tenant, sessionID, target string, body map[string]any) (json.RawMessage, error) {
	raw, err := moveBody(body)
	if err != nil {
		return nil, err
	}
	return c.fetch(ctx, sendSpec{method: http.MethodPost, path: dashboardChatPath(project, tenant, "/session/"+url.PathEscape(sessionID)+"/"+target), body: raw})
}

// DashboardChatCardStatus reads one card's current projection on the dashboard plane.
func (c *Client) DashboardChatCardStatus(ctx context.Context, project, tenant, sessionID, card, cardID string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodGet, path: dashboardChatPath(project, tenant, chatCardSuffix(sessionID, card, cardID))})
}

// DashboardChatCardDecide settles one card on the dashboard plane over the OAuth bearer.
func (c *Client) DashboardChatCardDecide(ctx context.Context, project, tenant, sessionID, card, cardID, outcome string) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]string{"outcome": outcome})
	if err != nil {
		return nil, err
	}
	return c.fetch(ctx, sendSpec{method: http.MethodPost, path: dashboardChatPath(project, tenant, chatCardSuffix(sessionID, card, cardID)+"/decision"), body: body})
}

// DashboardChatSend posts one dashboard turn over the OAuth bearer and prints its SSE frames.
func (c *Client) DashboardChatSend(ctx context.Context, project, tenant, sessionID, messageID, tier string, parts []map[string]any, out io.Writer) (ChatTurn, error) {
	msg := map[string]any{"session_id": sessionID, "message": map[string]any{"id": messageID, "parts": parts}}
	if tier != "" {
		msg["tier"] = tier
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return ChatTurn{}, err
	}
	return c.streamChatTurn(ctx, sendSpec{method: http.MethodPost, path: dashboardChatPath(project, tenant, "/message"), body: body, accept: "text/event-stream"}, out)
}

// ChatTurn is what one streamed turn yields: the run id (the `start` frame's messageId), the depth the
// host routed it to (X-Chat-Tier response header, "" on servers that don't send it) and the answer
// prose concatenated from the text-delta frames.
type ChatTurn struct {
	RunID  string
	Tier   string
	Answer string
}

// streamChatTurn runs one turn's SSE response to completion, echoing every line to out, and returns the
// turn plus the stream's own error frame as an error.
func (c *Client) streamChatTurn(ctx context.Context, spec sendSpec, out io.Writer) (ChatTurn, error) {
	resp, err := c.openStream(ctx, spec)
	if err != nil {
		return ChatTurn{}, err
	}
	return readChatStream(resp, out)
}

// ChatFollow attaches to a still-running run of an embed session (e.g. the host-started website review
// turn a card names in review_run_id) and prints its SSE frames like a sent turn. settled=true is the
// server's 204: the run already finished, so its answer is only in the transcript.
func (c *Client) ChatFollow(ctx context.Context, project, origin, token, sessionID, runID string, out io.Writer) (ChatTurn, bool, error) {
	path := "/chat/v1/session/" + url.PathEscape(sessionID) + "/runs/" + url.PathEscape(runID) + "/stream?project=" + url.QueryEscape(project)
	spec := embedSpec(http.MethodGet, path, origin, token, nil)
	spec.accept, spec.longStream = "text/event-stream", true
	return c.followChatRun(ctx, spec, out)
}

// DashboardChatFollow is ChatFollow on the dashboard plane over the OAuth bearer.
func (c *Client) DashboardChatFollow(ctx context.Context, project, tenant, sessionID, runID string, out io.Writer) (ChatTurn, bool, error) {
	path := dashboardChatPath(project, tenant, "/session/"+url.PathEscape(sessionID)+"/runs/"+url.PathEscape(runID)+"/stream")
	return c.followChatRun(ctx, sendSpec{method: http.MethodGet, path: path, accept: "text/event-stream", longStream: true}, out)
}

func (c *Client) followChatRun(ctx context.Context, spec sendSpec, out io.Writer) (ChatTurn, bool, error) {
	resp, err := c.openStream(ctx, spec)
	if err != nil {
		return ChatTurn{}, false, err
	}
	if resp.StatusCode == http.StatusNoContent {
		_ = resp.Body.Close()
		return ChatTurn{}, true, nil
	}
	turn, err := readChatStream(resp, out)
	return turn, false, err
}

// ChatAttachment streams one file of an embed session (an upload, or a card's screenshot) into w.
func (c *Client) ChatAttachment(ctx context.Context, project, origin, token, sessionID, attachmentID string, w io.Writer) error {
	path := "/chat/v1/attachments/" + url.PathEscape(attachmentID) + "?project=" + url.QueryEscape(project) + "&session=" + url.QueryEscape(sessionID)
	spec := embedSpec(http.MethodGet, path, origin, token, nil)
	spec.accept = "*/*"
	resp, err := c.openStream(ctx, spec)
	if err != nil {
		return err
	}
	return copyResponse(resp, w)
}

// DashboardChatAttachment is ChatAttachment on the dashboard plane: the session owner's own files.
func (c *Client) DashboardChatAttachment(ctx context.Context, project, tenant, sessionID, attachmentID string, w io.Writer) error {
	path := dashboardChatPath(project, tenant, "/attachments/"+url.PathEscape(attachmentID)) + "?session=" + url.QueryEscape(sessionID)
	resp, err := c.openStream(ctx, sendSpec{method: http.MethodGet, path: path, accept: "*/*"})
	if err != nil {
		return err
	}
	return copyResponse(resp, w)
}

// readChatStream reads one SSE response to completion, echoing every line to out; the body is closed.
func readChatStream(resp *http.Response, out io.Writer) (ChatTurn, error) {
	defer func() { _ = resp.Body.Close() }()

	turn := ChatTurn{Tier: resp.Header.Get("X-Chat-Tier")}
	var answer strings.Builder
	var streamError string
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		_, _ = fmt.Fprintln(out, line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var event struct {
			Type      string `json:"type"`
			MessageID string `json:"messageId"`
			Delta     string `json:"delta"`
			ErrorText string `json:"errorText"`
			Code      string `json:"code"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			continue
		}
		switch event.Type {
		case "start":
			turn.RunID = event.MessageID
		case "text-delta":
			answer.WriteString(event.Delta)
		case "error":
			streamError = event.ErrorText
			if streamError == "" {
				streamError = event.Code
			}
		}
	}
	turn.Answer = answer.String()
	if err := scanner.Err(); err != nil {
		return turn, &TransportError{Err: err}
	}
	if streamError != "" {
		return turn, fmt.Errorf("chat stream error: %s", streamError)
	}
	return turn, nil
}

// embedSpec is the transport spec for the chat embed plane: the credential is the widget/embed JWT
// rather than the OAuth bearer (a StaticToken, so the shared loop's 401-refresh step is a no-op), plus
// the origin header the server checks. Everything else — timeout, 429/5xx backoff on safe methods,
// verbatim error decoding — comes from the one transport loop.
func embedSpec(method, path, origin, token string, body []byte) sendSpec {
	return sendSpec{
		method:  method,
		path:    path,
		body:    body,
		headers: map[string]string{"X-RC-Embed-Origin": origin},
		tokens:  StaticToken(token),
	}
}
