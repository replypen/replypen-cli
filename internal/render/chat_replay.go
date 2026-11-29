package render

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// replayAnswerChars bounds the table's answer cell: enough to recognise the answer, the full text is
// in `-o json` or `rp run trace <run_id> --brief`.
const replayAnswerChars = 80

// ChatTurn is one sent chat turn (`rp project chat send`/`replay`); the `-o json` row of replay.
type ChatTurn struct {
	Turn      int     `json:"turn,omitempty"`
	Message   string  `json:"message,omitempty"`
	SessionID string  `json:"session_id"`
	RunID     string  `json:"run_id,omitempty"`
	Tier      string  `json:"tier,omitempty"`
	Secs      float64 `json:"secs"`
	Answer    string  `json:"answer,omitempty"`
	Error     string  `json:"error,omitempty"`
}

// ReplayStep is one executed step of `rp project chat replay` (the `-o json` row).
type ReplayStep struct {
	N         int      `json:"step"`
	Line      int      `json:"line"`
	Kind      string   `json:"kind"`
	Arg       string   `json:"arg"`
	SessionID string   `json:"session_id,omitempty"`
	RunID     string   `json:"run_id,omitempty"`
	Tier      string   `json:"tier,omitempty"`
	Secs      float64  `json:"secs"`
	State     string   `json:"state,omitempty"`
	Answer    string   `json:"answer,omitempty"`
	Cards     []string `json:"cards,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// ChatReplay prints the step table, then each session id and every tier change between consecutive
// turns of one session.
func ChatReplay(w io.Writer, steps []ReplayStep) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "#\tSTEP\tTIER\tSECS\tRUN_ID\tSTATE\tRESULT")
	for _, s := range steps {
		result := answerHead(s.Answer)
		switch {
		case s.Error != "":
			result = "FAIL: " + s.Error
		case strings.HasPrefix(s.Kind, "expect"):
			result = "ok"
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%.1f\t%s\t%s\t%s\n", s.N, s.Kind+" "+answerHead(s.Arg), dash(s.Tier), s.Secs, dash(s.RunID), dash(s.State), result)
	}
	_ = tw.Flush()
	prevSession, prevTier := "", ""
	var switches []string
	for _, s := range steps {
		if s.SessionID != "" && s.SessionID != prevSession {
			_, _ = fmt.Fprintf(w, "session_id: %s\n", s.SessionID)
			prevSession, prevTier = s.SessionID, ""
		}
		if s.Tier != "" {
			if prevTier != "" && prevTier != s.Tier {
				switches = append(switches, fmt.Sprintf("switched at step %d (%s → %s)", s.N, prevTier, s.Tier))
			}
			prevTier = s.Tier
		}
	}
	for _, s := range switches {
		_, _ = fmt.Fprintln(w, s)
	}
}

func answerHead(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > replayAnswerChars {
		s = string(r[:replayAnswerChars-1]) + "…"
	}
	if s == "" {
		return "-"
	}
	return s
}
