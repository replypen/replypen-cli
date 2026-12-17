package render

import (
	"fmt"
	"io"

	"github.com/replypen/replypen-cli/internal/client"
)

// DatabaseCheck renders the schema-change check: references to each planned drop/rename (uncertain lines
// apart), then the configured names the live schema already lacks. clean=false when a reference or a
// missing name blocks the change.
func DatabaseCheck(w io.Writer, r *client.DatabaseCheckResponse) (clean bool) {
	scope := "every database"
	if r.DSNEnv != "" {
		scope = r.DSNEnv
	}
	_, _ = fmt.Fprintf(w, "Project %s · %s\n", r.Project, scope)

	if len(r.Targets) > 0 {
		var refs, uncertain []client.DatabaseCheckRef
		for _, ref := range r.References {
			if ref.Certainty == "uncertain" {
				uncertain = append(uncertain, ref)
			} else {
				refs = append(refs, ref)
			}
		}
		_, _ = fmt.Fprintf(w, "\nReferences to the planned change — %d\n", len(refs))
		for _, t := range r.Targets {
			if t.RenameTo != "" {
				name := t.Table
				if t.Column != "" {
					name += "." + t.Column
				}
				_, _ = fmt.Fprintf(w, "  %s → %s\n", name, t.RenameTo)
			}
		}
		if len(refs) == 0 {
			_, _ = fmt.Fprintln(w, "  ok — nothing in ReplyPen names it")
		}
		for _, ref := range refs {
			_, _ = fmt.Fprintf(w, "  ! %-6s %s  %s: %s  (%s)\n", ref.Certainty, ref.Target, ref.Source, ref.Location, dsnOr(ref.DSNEnv))
		}
		if len(uncertain) > 0 {
			_, _ = fmt.Fprintf(w, "\nRead these — the column with its table elsewhere in the file (%d, not counted)\n", len(uncertain))
			for _, ref := range uncertain {
				_, _ = fmt.Fprintf(w, "  ? %s  %s: %s\n", ref.Target, ref.Source, ref.Location)
			}
		}
		if r.SourcesTruncated > 0 {
			_, _ = fmt.Fprintf(w, "  … %d more source line(s) not listed\n", r.SourcesTruncated)
		}
		if r.SourcesIncomplete {
			_, _ = fmt.Fprintln(w, "  ? the brain/mirror scan did not finish: the source listing is partial")
		}
	}

	_, _ = fmt.Fprintf(w, "\nCurrent config vs live schema — %d missing\n", len(r.Missing))
	unchecked := 0
	for _, l := range r.Live {
		if !l.Checked {
			unchecked++
			_, _ = fmt.Fprintf(w, "  ? %s not checked: %s\n", l.DSNEnv, l.Error)
		}
	}
	if len(r.Missing) == 0 && unchecked == 0 {
		_, _ = fmt.Fprintln(w, "  ok — no name a run needs is missing")
	}
	for _, m := range r.Missing {
		_, _ = fmt.Fprintf(w, "  ! %s gone from %s, named by %s: %s\n", m.Target, m.DSNEnv, m.Source, m.Location)
	}
	if len(r.Warnings) > 0 {
		_, _ = fmt.Fprintf(w, "\nStale, fail-safe; keep or remove after review (%d, not counted)\n", len(r.Warnings))
		_, _ = fmt.Fprintln(w, "  a rename is not guarded under its new name: check where the data moved")
		for _, m := range r.Warnings {
			_, _ = fmt.Fprintf(w, "  ~ %s absent from %s, named by %s: %s\n", m.Target, m.DSNEnv, m.Source, m.Location)
		}
	}

	if r.Blocking() {
		_, _ = fmt.Fprintln(w, "\nFix each reference in ReplyPen (project settings / database controls / brain) before the drop; a config change is never automatic.")
	}
	return !r.Blocking()
}

func dsnOr(dsn string) string {
	if dsn == "" {
		return "database not recorded"
	}
	return dsn
}
