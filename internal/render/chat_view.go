package render

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/replypen/replypen-cli/internal/client"
)

// ChatViewTarget is how the printed next commands address the conversation: the plane flags a caller
// re-uses (`--lane setup --project p`, or `--token "$TOK"`) and the session.
type ChatViewTarget struct {
	Flags     string
	SessionID string
}

// ChatView renders a session view for an agent or a person: the latest answer, the open question set,
// the cards with their reviewable content, and the exact command per move. Settled cards of the latest
// turn are listed too, so a decision's outcome is visible.
func ChatView(w io.Writer, v client.ChatSessionView, t ChatViewTarget) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	head := "session: " + t.SessionID + "  state: " + v.State
	if v.LastRunID != "" {
		head += "  last run: " + v.LastRunID
	}
	if v.ActiveRunID != "" {
		head += "  running: " + v.ActiveRunID
	}
	p("%s\n", head)
	if strings.TrimSpace(v.LastAnswer) != "" {
		p("\nanswer:\n%s\n", indent(strings.TrimSpace(v.LastAnswer), "  "))
	}
	if q := v.Questions; q != nil {
		p("\nquestions (%s):\n", q.QuestionSetID)
		for _, item := range q.Questions {
			line := "  - " + item.ID + " (" + item.Kind + "): " + item.Prompt
			if len(item.Options) > 0 {
				var opts []string
				for _, o := range item.Options {
					opts = append(opts, o.Value)
				}
				line += "  [" + strings.Join(opts, " | ") + "]"
			}
			p("%s\n", line)
		}
		p("  answer: rp project chat send%s --session %s", t.Flags, t.SessionID)
		for _, item := range q.Questions {
			p(" --answer %s=<value>", item.ID)
		}
		p("\n")
	}
	for _, c := range v.Cards {
		mark := "settled"
		if c.Open {
			mark = "OPEN"
		}
		if c.Busy {
			mark = "BUSY"
		}
		p("\ncard %s [%s] %s", c.Ref, mark, c.State)
		if c.Summary != "" {
			p(": %s", oneLine(c.Summary))
		}
		p("\n")
		cardContent(w, c.Content)
		if c.Hint != "" {
			p("  note: %s\n", c.Hint)
		}
		for _, m := range c.Moves {
			cmd := fmt.Sprintf("rp project chat decide%s %s %s %s", t.Flags, t.SessionID, c.Ref, m.Outcome)
			if m.Input != nil {
				opt := "optional"
				if m.Input.Required {
					opt = "required"
				}
				cmd += fmt.Sprintf(" [--text …  # %s %s: %s]", opt, m.Input.Field, m.Input.Hint)
			}
			p("  → %-12s %s\n", m.Label, cmd)
		}
	}
	switch v.State {
	case "running":
		p("\nnext: a turn is still running; read again with `rp project chat session%s %s`\n", t.Flags, t.SessionID)
	case "closed":
		p("\nthe conversation is closed\n")
	default:
		p("\nnext: rp project chat send%s --session %s \"…\"\n", t.Flags, t.SessionID)
	}
}

// cardContent prints the reviewable part of a card without knowing its kind: the fields a person reads
// on the page (a proposed file and diff, an action's parameters and preview, a result), by name.
func cardContent(w io.Writer, c map[string]any) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	str := func(k string) string { s, _ := c[k].(string); return strings.TrimSpace(s) }
	if s := str("scope_name"); s != "" {
		p("  scope: %s\n", s)
	}
	if s := str("target_name"); s != "" {
		p("  target: %s %s\n", str("target_level"), s)
	}
	if v, ok := c["proposed_value"]; ok {
		p("  current: %v → proposed: %v\n", c["current_effective"], v)
	}
	if s := str("impact_summary"); s != "" {
		p("  impact: %s\n", oneLine(s))
	}
	if s := str("destination"); s != "" {
		p("  sends credentials to: %s\n", s)
	}
	if origins, ok := c["sign_in_origins"].([]any); ok && len(origins) > 0 {
		p("  sign-in reaches: %v\n", origins)
	}
	for _, k := range []string{"domain_mismatch", "sign_in_mismatch"} {
		if b, _ := c[k].(bool); b {
			p("  WARNING: %s (the destination is not on the vendor's own domain)\n", k)
		}
	}
	for _, k := range []string{"email_from", "sms_via", "email_subject"} {
		if s := str(k); s != "" {
			p("  %s: %s\n", k, oneLine(s))
		}
	}
	for _, k := range []string{"email_body", "sms_body"} {
		if s := str(k); s != "" {
			p("  %s:\n%s\n", k, indent(s, "    | "))
		}
	}
	if rs, ok := c["recipients"].([]any); ok {
		p("  recipients (%d):\n", len(rs))
		for _, r := range rs {
			m, _ := r.(map[string]any)
			line := fmt.Sprint(m["name"])
			for _, ch := range []string{"email", "sms"} {
				if d, ok := m[ch].(map[string]any); ok {
					line += fmt.Sprintf("  %s: %v (%v)", ch, d["destination"], d["state"])
				}
			}
			p("    - %s\n", line)
		}
	}
	if warn, ok := c["warnings"].([]any); ok {
		for _, x := range warn {
			p("  warning: %v\n", x)
		}
	}
	if files, ok := c["files"].([]any); ok {
		for _, f := range files {
			if m, ok := f.(map[string]any); ok {
				path, _ := m["path"].(string)
				title, _ := m["title"].(string)
				p("  file: %s %s\n", path, parens(title))
			}
		}
	}
	if params, ok := c["params"].([]any); ok {
		for _, pr := range params {
			if m, ok := pr.(map[string]any); ok {
				val := m["display_value"]
				if val == nil || val == "" {
					val = m["value"]
				}
				p("  param: %v = %v\n", m["label"], val)
			}
		}
	}
	if prev, ok := c["preview"].(map[string]any); ok {
		if s, _ := prev["summary"].(string); s != "" {
			p("  preview: %s\n", oneLine(s))
		}
		if warn, ok := prev["warnings"].([]any); ok {
			for _, x := range warn {
				p("  warning: %v\n", x)
			}
		}
	}
	for _, k := range []string{"result_summary", "text", "instruction", "error", "preview_url", "live_url"} {
		if s := str(k); s != "" {
			p("  %s: %s\n", k, oneLine(s))
		}
	}
	if s := str("path"); s != "" && str("content") != "" {
		p("  write %s:\n%s\n", s, indent(str("content"), "    | "))
	}
	if s := str("patch_diff"); s != "" {
		p("  diff:\n%s\n", indent(s, "    "))
	}
}

func parens(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

// ChatViewJSON is the `-o json` document of `send`/`decide`: the turn handles plus the view.
func ChatViewJSON(handles map[string]any, v client.ChatSessionView) (json.RawMessage, error) {
	out := map[string]any{"view": v}
	keys := make([]string, 0, len(handles))
	for k := range handles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if handles[k] != nil && handles[k] != "" {
			out[k] = handles[k]
		}
	}
	return json.Marshal(out)
}
