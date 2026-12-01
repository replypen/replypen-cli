package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/outputspill"
	"github.com/replypen/replypen-cli/internal/render"
)

func newCapabilitiesCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "capabilities",
		Short: "List direct production primitives available to this login",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.Capabilities(e.ctx(), e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-capabilities", raw)
			}
			render.Capabilities(e.out, resp)
			return nil
		},
	}
}

func newConsoleDatabaseCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "database", Short: "Access guarded production databases"}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List available databases",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				c, err := e.newClient()
				if err != nil {
					return err
				}
				resp, raw, err := c.DBList(e.ctx(), e.scopeProject(), e.scopeTenant())
				if err != nil {
					return err
				}
				if e.jsonOut() {
					return e.renderJSON("console-db-list", raw)
				}
				render.DBList(e.out, resp)
				return nil
			},
		},
		newDBSchemaCmd(e),
		newDBQueryCmd(e),
	)
	return cmd
}

func newDBSchemaCmd(e *env) *cobra.Command {
	var table string
	var ident consoleIdentityFlags
	cmd := &cobra.Command{
		Use:   "schema <db>",
		Short: "Fetch database schema, optionally one table",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			bind, err := ident.binding()
			if err != nil {
				return err
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.DBSchema(e.ctx(), args[0], table, e.scopeProject(), e.scopeTenant(), bind)
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-db-schema", raw)
			}
			render.DBSchema(e.out, resp)
			return nil
		},
	}
	cmd.Flags().StringVar(&table, "table", "", "limit schema to one table name")
	addConsoleIdentityFlags(cmd, &ident)
	return cmd
}

func newDBQueryCmd(e *env) *cobra.Command {
	const maxAllPageRows = 5000
	var limit int
	var write bool
	var dryRun bool
	var all bool
	var allowTruncated bool
	var format string
	var out string
	var paramValues []string
	var ident consoleIdentityFlags
	cmd := &cobra.Command{
		Use:   "query <db> <sql|->",
		Short: "Run a guarded production database query",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRun && !write {
				return fmt.Errorf("--dry-run requires --write; reads are already side-effect free")
			}
			if all && write {
				return fmt.Errorf("--all cannot be combined with --write")
			}
			if limit > 500 && !all {
				return fmt.Errorf("--limit above 500 requires --all")
			}
			if limit > maxAllPageRows {
				return fmt.Errorf("--limit cannot exceed %d", maxAllPageRows)
			}
			bind, err := ident.binding()
			if err != nil {
				return err
			}
			if write && (bind.Principal != nil || bind.ChatToken != "") {
				return fmt.Errorf("--write runs project-level; it cannot be bound to a principal or chat token")
			}
			sql, err := consoleInput(e, args[1])
			if err != nil {
				return err
			}
			params, err := parseConsoleParams(paramValues)
			if err != nil {
				return err
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			req := client.DBQueryRequest{SQL: sql, Params: params, Limit: limit, All: all, Write: write, DryRun: dryRun, Principal: bind.Principal, ChatToken: bind.ChatToken}
			if all {
				if format == "" {
					format = "json"
				}
				if queryFormatExtension(format) == "" {
					return fmt.Errorf("--format must be json, ndjson, csv, or tsv")
				}
				return streamAllDBQuery(e, c, args[0], req, format, out)
			}
			resp, err := c.DBQuery(e.ctx(), args[0], req, e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			if resp.LimitClamped {
				return fmt.Errorf("--limit was clamped by the server to %d; choose a value at or below the server maximum", resp.Limit)
			}
			if resp.Truncated && !allowTruncated {
				return truncationError(fmt.Sprintf("query returned more than %d rows; rerun with --all or --allow-truncated", resp.RowCount))
			}
			explicitFormat := cmd.Flags().Changed("format")
			if out == "" && !explicitFormat {
				if !e.jsonOut() {
					render.DBQuery(e.out, resp)
					return nil
				}
				raw, err := json.Marshal(resp)
				if err != nil {
					return fmt.Errorf("encode query response: %w", err)
				}
				return e.renderJSON("console-db-query-"+shortRunID(resp.RunID), raw)
			}
			if format == "" {
				format = "json"
			}
			ext := queryFormatExtension(format)
			if ext == "" {
				return fmt.Errorf("--format must be json, ndjson, csv, or tsv")
			}
			target, err := openOutputTarget(e, out, "console-db-query-"+shortRunID(resp.RunID)+ext, format)
			if err != nil {
				return err
			}
			encoder, err := newQueryOutputEncoder(target.Writer(), format, resp.Columns)
			if err != nil {
				target.abort()
				return err
			}
			if err := encoder.writeRows(resp.Rows); err != nil {
				target.abort()
				return err
			}
			if err := encoder.finish(len(resp.Rows), resp.Truncated); err != nil {
				target.abort()
				return err
			}
			return target.finish(e, resp.Truncated)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "max inline rows, or --all stream batch size (defaults: 500 inline, 5000 all; max 5000)")
	cmd.Flags().BoolVar(&write, "write", false, "execute against the project's sealed write-plane DSN (<X>_WRITE_DSN in .env.action) and COMMIT; requires scope console:db:write")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "execute on the write plane, report rows affected + RETURNING rows, then ROLL BACK; requires --write")
	cmd.Flags().BoolVar(&all, "all", false, "stream every row from one repeatable-read database snapshot")
	cmd.Flags().BoolVar(&allowTruncated, "allow-truncated", false, "accept an inline result that the server truncated")
	cmd.Flags().StringVar(&format, "format", "", "query data format: json|ndjson|csv|tsv")
	cmd.Flags().StringVar(&out, "out", "", "write data to PATH; - writes stdout; auto writes a unique .replypen/output artifact")
	cmd.Flags().StringArrayVar(&paramValues, "param", nil, "bind @k in SQL as text using k=v (repeatable)")
	addConsoleIdentityFlags(cmd, &ident)
	return cmd
}

func streamAllDBQuery(e *env, c *client.Client, db string, req client.DBQueryRequest, format, out string) error {
	var target *outputTarget
	var encoder *queryOutputEncoder
	abort := func() {
		if target != nil {
			target.abort()
		}
	}
	meta, err := c.DBQueryStream(e.ctx(), db, req, e.scopeProject(), e.scopeTenant(),
		func(header *client.DBQueryStreamHeader) error {
			if header.LimitClamped {
				return fmt.Errorf("--limit was clamped by the server to %d; choose a value at or below the server maximum", header.BatchSize)
			}
			ext := queryFormatExtension(format)
			var err error
			target, err = openOutputTarget(e, out, "console-db-query-"+shortRunID(header.RunID)+ext, format)
			if err != nil {
				return err
			}
			encoder, err = newQueryOutputEncoder(target.Writer(), format, header.Columns)
			return err
		},
		func(row []any) error {
			if encoder == nil {
				return fmt.Errorf("query stream row arrived before columns")
			}
			return encoder.writeRows([][]any{row})
		},
	)
	if err != nil {
		abort()
		return err
	}
	if target == nil || encoder == nil {
		abort()
		return fmt.Errorf("query stream omitted its header")
	}
	if err := encoder.finish(meta.RowCount, false); err != nil {
		abort()
		return err
	}
	return target.finish(e, false)
}

func queryFormatExtension(format string) string {
	switch format {
	case "json":
		return ".json"
	case "ndjson":
		return ".ndjson"
	case "csv":
		return ".csv"
	case "tsv":
		return ".tsv"
	default:
		return ""
	}
}

func newBashCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "bash", Short: "List or run workspace console commands"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List cataloged brain scripts",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.BashList(e.ctx(), e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-bash-list", raw)
			}
			render.BashList(e.out, resp)
			return nil
		},
	})
	var timeout int
	var out string
	var ident consoleIdentityFlags
	runCmd := &cobra.Command{
		Use:   "run [--timeout N] <command|->",
		Short: "Run one command in the guarded workspace console",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			bind, err := ident.binding()
			if err != nil {
				return err
			}
			command, err := consoleInput(e, args[0])
			if err != nil {
				return err
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.BashRun(e.ctx(), client.BashRunRequest{Command: command, TimeoutS: timeout, Principal: bind.Principal, ChatToken: bind.ChatToken}, e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			hint := stdoutTruncationHint(e, resp, bind)
			if out == "" {
				if e.jsonOut() {
					if err := e.renderJSONHinted(bashRunLabel(resp), raw, hint); err != nil {
						return err
					}
				} else {
					manifest, err := outputspill.MaybeSpillJSON(e.spillConfig(), bashRunLabel(resp), raw)
					if err != nil {
						return err
					}
					render.BashRun(e.out, resp, bashArtifacts(manifest))
					if hint != "" {
						_, _ = fmt.Fprintln(e.out, hint)
					}
				}
			} else {
				format := "text"
				ext := ".txt"
				if e.jsonOut() {
					format, ext = "json", ".json"
				}
				target, err := openOutputTarget(e, out, "console-bash-run-"+shortRunID(resp.RunID)+ext, format)
				if err != nil {
					return err
				}
				// Text --out is the command's whole stdout: a truncated one is fetched in full from the
				// sandbox copy the host kept, so the file never silently ends mid-stream.
				var werr error
				fullFetched := false
				switch {
				case e.jsonOut():
					_, werr = target.Writer().Write(append(raw, '\n'))
				case resp.StdoutTruncated && resp.StdoutPath != "":
					werr = c.FileGet(e.ctx(), resp.StdoutPath, e.scopeProject(), e.scopeTenant(), bind, target.Writer())
					fullFetched = werr == nil
				default:
					_, werr = target.Writer().Write([]byte(resp.Stdout))
				}
				if werr != nil {
					target.abort()
					return werr
				}
				if err := target.finish(e, resp.StdoutTruncated && !fullFetched); err != nil {
					return err
				}
				if hint != "" && !fullFetched {
					_, _ = fmt.Fprintln(e.err, hint)
				}
				if !e.jsonOut() && resp.Stderr != "" {
					_, _ = fmt.Fprint(e.err, resp.Stderr)
					if resp.Stderr[len(resp.Stderr)-1] != '\n' {
						_, _ = fmt.Fprintln(e.err)
					}
				}
			}
			if resp.ExitCode != 0 || resp.TimedOut {
				return remoteExitError()
			}
			return nil
		},
	}
	runCmd.Flags().IntVar(&timeout, "timeout", 0, "per-command timeout in seconds")
	runCmd.Flags().StringVar(&out, "out", "", "write command data to PATH; - writes stdout; auto writes a unique .replypen/output artifact")
	addConsoleIdentityFlags(runCmd, &ident)
	cmd.AddCommand(runCmd)
	return cmd
}

// consoleChatTokenEnv supplies --chat-token when the flag is absent, so the token need not sit in argv.
const consoleChatTokenEnv = "RP_CHAT_TOKEN"

// consoleIdentityFlags are who a console call runs as. The console defaults to the login's own (unscoped)
// view; --principal-* binds an end user's projection (scoped rows, hidden_tables, the credential fence);
// --chat-token runs as that user's chat turn exactly, including the credentials the app minted into the
// token. Validated by binding().
type consoleIdentityFlags struct {
	kind, id, chatToken string
	cmd                 *cobra.Command
}

func addConsoleIdentityFlags(cmd *cobra.Command, f *consoleIdentityFlags) {
	f.cmd = cmd
	cmd.Flags().StringVar(&f.kind, "principal-kind", "", "bind the call to a principal kind (e.g. kampadmin_admin); requires --principal-id")
	cmd.Flags().StringVar(&f.id, "principal-id", "", "principal external id (the asserted identity); requires --principal-kind")
	cmd.Flags().StringVar(&f.chatToken, "chat-token", "", "run as the end user an embed chat token names, like their chat turn (default $"+consoleChatTokenEnv+" when no --principal-*)")
}

// binding applies the pair rule of `rp ask` to --principal-*, and keeps --chat-token exclusive with it.
// $RP_CHAT_TOKEN fills in only when neither is given, so an exported token never collides with an
// explicit principal.
func (f consoleIdentityFlags) binding() (client.ConsoleBinding, error) {
	principal, err := principalFromFlags(f.kind, f.id, "", "")
	if err != nil {
		return client.ConsoleBinding{}, err
	}
	token := strings.TrimSpace(f.chatToken)
	// A blank token is a failed mint (e.g. --chat-token "$EMPTY"), never a request for the login's own view.
	if token == "" && f.cmd != nil && f.cmd.Flags().Changed("chat-token") {
		return client.ConsoleBinding{}, fmt.Errorf("--chat-token is empty")
	}
	if principal != nil && token != "" {
		return client.ConsoleBinding{}, fmt.Errorf("--chat-token and --principal-kind/--principal-id are mutually exclusive: the token names its own principal")
	}
	if principal == nil && token == "" {
		if raw, set := os.LookupEnv(consoleChatTokenEnv); set {
			if token = strings.TrimSpace(raw); token == "" {
				return client.ConsoleBinding{}, fmt.Errorf("$%s is set but empty; unset it to run as your own login", consoleChatTokenEnv)
			}
		}
	}
	return client.ConsoleBinding{Principal: principal, ChatToken: token}, nil
}

func newActionCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "action", Short: "Inspect and execute guarded ReplyPen actions"}
	cmd.AddCommand(actionListCmd(e), actionShowCmd(e), actionExecCmd(e, true), actionExecCmd(e, false))
	return cmd
}

func actionListCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List available actions",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.ActionList(e.ctx(), e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-action-list", raw)
			}
			render.ActionList(e.out, resp)
			return nil
		},
	}
}

func actionShowCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show one action manifest",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.ActionShow(e.ctx(), args[0], e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-action-show-"+args[0], raw)
			}
			render.ActionShow(e.out, resp)
			return nil
		},
	}
}

func actionExecCmd(e *env, dry bool) *cobra.Command {
	verb := "run"
	short := "Execute an action"
	long := ""
	if dry {
		verb = "preflight"
		short = "Run the action's preflight.py in the console workspace, then the Embassy dry-run"
		long = "The brain's Python actions/<id>/preflight.py runs first in the session workspace " +
			"(composed grounding env, tenant-scoped DSNs) and reports {ok, summary, observed, resource_url}.\n" +
			"A refusal short-circuits: status is preflight_failed and no dry-run is attempted.\n" +
			"On Embassy projects a passing preflight is followed by the Embassy would_execute dry-run " +
			"(digest/schema/tenant checked on the customer app); hosted projects stop after the preflight.\n" +
			"Nothing is executed either way."
	}
	var params string
	cmd := &cobra.Command{
		Use:   verb + " <id> --params '{...}'",
		Short: short,
		Long:  long,
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			var p map[string]any
			if params != "" {
				if err := json.Unmarshal([]byte(params), &p); err != nil {
					return fmt.Errorf("parse --params JSON: %w", err)
				}
			}
			req := client.ActionExecRequest{Params: p}
			var resp *client.ActionExecResponse
			var raw json.RawMessage
			if dry {
				resp, raw, err = c.ActionPreflight(e.ctx(), args[0], req, e.scopeProject(), e.scopeTenant())
			} else {
				resp, raw, err = c.ActionRun(e.ctx(), args[0], req, e.scopeProject(), e.scopeTenant())
			}
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("console-action-"+verb+"-"+args[0], raw)
			}
			render.ActionExec(e.out, resp)
			return nil
		},
	}
	cmd.Flags().StringVar(&params, "params", "", "JSON object of action params")
	return cmd
}

func bashRunLabel(r *client.BashRunResponse) string {
	return fmt.Sprintf("bash-run-%s-seq-%d", shortRunID(r.RunID), r.Seq)
}

// bashArtifacts maps the spill manifest's stdout/stderr entries into render's own artifact type, so
// internal/render never has to import internal/outputspill (it stays a leaf over internal/client).
func bashArtifacts(m *outputspill.Manifest) map[string]render.SpillArtifact {
	if m == nil {
		return nil
	}
	arts := map[string]render.SpillArtifact{}
	for _, name := range []string{"stdout", "stderr"} {
		art, ok := m.Artifacts[name]
		if !ok {
			continue
		}
		out := render.SpillArtifact{Path: art.Path, Bytes: art.Bytes, Lines: art.Lines, Hints: art.Hints}
		if art.Preview != nil {
			out.Head, out.Tail = art.Preview.Head, art.Preview.Tail
		}
		arts[name] = out
	}
	return arts
}
