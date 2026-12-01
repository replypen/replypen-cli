package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
)

// chatScheduleCmd manages the caller's own scheduled chats on the dashboard plane (same rules as the
// chat page's Scheduled section). Creating one stays a chat turn: ask the chat to schedule it.
func chatScheduleCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "schedule", Short: "List, show, edit, run or delete your own scheduled chats (create one by asking the chat)"}
	scopedAs := func(print func(json.RawMessage) error, fn func(c *client.Client, project, tenant string) (json.RawMessage, error)) error {
		project := e.scopeProject()
		if project == "" {
			return fmt.Errorf("needs a project: run inside a brain checkout or pass --project (and --tenant for a tenant's chat)")
		}
		c, err := e.newClient()
		if err != nil {
			return err
		}
		raw, err := fn(c, project, e.scopeTenant())
		if err != nil {
			return err
		}
		return print(raw)
	}
	scoped := func(fn func(c *client.Client, project, tenant string) (json.RawMessage, error)) error {
		return scopedAs(func(raw json.RawMessage) error { return e.renderJSON("chat-schedule", raw) }, fn)
	}

	ls := &cobra.Command{Use: "ls", Short: "List your scheduled chats at this scope", Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
		print := func(raw json.RawMessage) error { return printScheduleList(e, raw) }
		if e.jsonOut() {
			print = func(raw json.RawMessage) error { return e.renderJSON("chat-schedule", raw) }
		}
		return scopedAs(print, func(c *client.Client, p, t string) (json.RawMessage, error) {
			return c.DashboardSchedules(e.ctx(), p, t)
		})
	}}

	show := &cobra.Command{Use: "show <id>", Short: "Show one schedule: prompt, timing, recent runs", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return scoped(func(c *client.Client, p, t string) (json.RawMessage, error) {
			return c.DashboardSchedule(e.ctx(), p, t, strings.TrimSpace(args[0]))
		})
	}}

	var title, prompt, promptFile, timezone, rules string
	var enable, disable bool
	edit := &cobra.Command{Use: "edit <id>", Short: "Change title, prompt, timezone, rules or pause/resume; unset flags stay as they are", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		patch, err := schedulePatch(e, cmd, title, prompt, promptFile, timezone, rules, enable, disable)
		if err != nil {
			return err
		}
		return scoped(func(c *client.Client, p, t string) (json.RawMessage, error) {
			return c.DashboardScheduleUpdate(e.ctx(), p, t, strings.TrimSpace(args[0]), patch)
		})
	}}
	edit.Flags().StringVar(&title, "title", "", "new title")
	edit.Flags().StringVar(&prompt, "prompt", "", "new prompt")
	edit.Flags().StringVar(&promptFile, "prompt-file", "", "read the new prompt from a file (- = stdin)")
	edit.Flags().StringVar(&timezone, "timezone", "", "IANA timezone, e.g. Europe/Brussels")
	edit.Flags().StringVar(&rules, "rules", "", `timing rows as JSON, e.g. '[{"time":"06:00","days":[1,2,3,4,5]}]' (1 = Monday)`)
	edit.Flags().BoolVar(&enable, "enable", false, "resume a paused schedule (restarts from now, never a missed slot)")
	edit.Flags().BoolVar(&disable, "disable", false, "pause the schedule")

	runNow := &cobra.Command{Use: "run <id>", Short: "Run a schedule now; the report opens as a new conversation", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return scoped(func(c *client.Client, p, t string) (json.RawMessage, error) {
			return c.DashboardScheduleRun(e.ctx(), p, t, strings.TrimSpace(args[0]))
		})
	}}

	rm := &cobra.Command{Use: "rm <id>", Short: "Delete a schedule; its generated conversations stay", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return scoped(func(c *client.Client, p, t string) (json.RawMessage, error) {
			return c.DashboardScheduleDelete(e.ctx(), p, t, strings.TrimSpace(args[0]))
		})
	}}

	cmd.AddCommand(ls, show, edit, runNow, rm)
	return cmd
}

func schedulePatch(e *env, cmd *cobra.Command, title, prompt, promptFile, timezone, rules string, enable, disable bool) (map[string]any, error) {
	patch := map[string]any{}
	set := cmd.Flags().Changed
	if set("title") {
		patch["title"] = title
	}
	if set("prompt") && set("prompt-file") {
		return nil, fmt.Errorf("pass --prompt or --prompt-file, not both")
	}
	if set("prompt") {
		patch["prompt"] = prompt
	}
	if set("prompt-file") {
		b, err := readCLIFile(e.in, promptFile)
		if err != nil {
			return nil, err
		}
		patch["prompt"] = strings.TrimSpace(string(b))
	}
	if set("timezone") {
		patch["timezone"] = timezone
	}
	if set("rules") {
		var rows []map[string]any
		if err := json.Unmarshal([]byte(rules), &rows); err != nil || len(rows) == 0 {
			return nil, fmt.Errorf(`--rules must be a non-empty JSON array like '[{"time":"06:00","days":[1,2,3,4,5,6,7]}]'`)
		}
		patch["rules"] = rows
	}
	if enable && disable {
		return nil, fmt.Errorf("pass --enable or --disable, not both")
	}
	if enable || disable {
		patch["enabled"] = enable
	}
	if len(patch) == 0 {
		return nil, fmt.Errorf("nothing to change: pass --title, --prompt/--prompt-file, --timezone, --rules, --enable or --disable")
	}
	return patch, nil
}

type scheduleRow struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	State     string  `json:"state"`
	NextRunAt *string `json:"next_run_at"`
	ManagedBy string  `json:"managed_by"`
	LastRun   *struct {
		ScheduledFor string `json:"scheduled_for"`
		State        string `json:"state"`
	} `json:"last_run"`
}

func (s scheduleRow) line() string {
	next, last := "-", "-"
	if s.NextRunAt != nil {
		next = *s.NextRunAt
	}
	if s.LastRun != nil {
		last = s.LastRun.ScheduledFor + " " + s.LastRun.State
	}
	return fmt.Sprintf("%s  %-7s next %s  last %s  %s", s.ID, s.State, next, last, s.Title)
}

// printScheduleList prints the caller's own schedules, then (for an admin) everyone else's at the scope,
// read-only, with who manages each.
func printScheduleList(e *env, raw json.RawMessage) error {
	var body struct {
		Enabled   bool          `json:"enabled"`
		Schedules []scheduleRow `json:"schedules"`
		Shared    []scheduleRow `json:"shared"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("decode schedules: %w", err)
	}
	if !body.Enabled {
		_, _ = fmt.Fprintln(e.out, "scheduled chats are off at this scope")
	}
	if len(body.Schedules) == 0 {
		_, _ = fmt.Fprintln(e.out, "no schedules of yours at this scope")
	}
	for _, s := range body.Schedules {
		_, _ = fmt.Fprintln(e.out, s.line())
	}
	if len(body.Shared) > 0 {
		_, _ = fmt.Fprintln(e.out, "scheduled by others (read-only):")
	}
	for _, s := range body.Shared {
		who := s.ManagedBy
		if who == "" {
			who = "a colleague"
		}
		_, _ = fmt.Fprintf(e.out, "%s  (managed by %s)\n", s.line(), who)
	}
	return nil
}
