package cli

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/render"
)

// newDatabaseCmd: `rp project database ls/get/set` over the databases collection (id = dsn) plus a
// `controls` sub-group over the nested /databases/{dsn}/controls sub-resource. Guarded production reads
// live separately at `rp dev console database`.
func newDatabaseCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "database",
		Short: "Manage registered databases (list/read/update + access controls)",
		Long: `Manage registered databases (list/read/update + access controls).

There is no "database add": a database EXISTS because a sealed grounding env key named
<PROJECT>_<DBKEY>_DSN exists. To register one (read-only DB role; the ReplyPen box must be
network-allowlisted by your DB provider):

  printf %s "$DSN" | rp project env set key=<PROJECT>_<DBKEY>_DSN

<dbkey> lowercased is the db= short name brain scripts use: PROBACKUP_BACKUPS_DSN <-> lib.db(db="backups").
Verify the DSN env actually resolves with ` + "`rp dev console database list`" + `.

` + "`ls`" + ` here lists the DSNs this project has CONFIGURED (description, scope manifest, or PII columns) —
a brand-new DSN shows up once you annotate it: ` + "`rp project database set <PROJECT>_<DBKEY>_DSN description=…`" + `.

` + "`*_WRITE_DSN`" + ` keys are the action/write plane (--plane action), not grounding databases.`,
	}
	cmd.AddCommand(
		listSubCmd(e, "databases"),
		withDSNHint(getSubCmd(e, "databases", "dsn")),
		withDSNHint(databaseSetCmd(e)),
		newDatabaseControlsCmd(e),
		newDatabasePreviewCmd(e),
		newDatabaseCheckCmd(e),
	)
	return cmd
}

// newDatabaseCheckCmd: `rp project database check [<dsn>] --drop t.c --rename t.a=b` over GET
// /api/v1/databases/check. Read-only, config:read: a system-of-record developer runs it before a
// migration without the ReplyPen repo. Exit 0 clean, 1 references or missing names, 5 incomplete.
func newDatabaseCheckCmd(e *env) *cobra.Command {
	var drops, renames []string
	cmd := &cobra.Command{
		Use:   "check [<dsn>]",
		Short: "Before dropping/renaming a table or column: list what in ReplyPen names it; exits 1 when something does",
		Long: `Before a migration drops or renames a table or column, list every place ReplyPen names it:
project settings (the PII directory mapping), database controls (scope manifest: tables, columns,
via/row filters, column expressions, masked-fields SQL), PII columns, principal manifest SQL, and the
brain and mirror code ReplyPen runs (.py/.sql/.sh and yaml/toml/json, as a run sees it: hidden files
never match), as file:line. Config fields are "exact"; config SQL and code
are "likely" (the table named within 15 lines of the column); a column with its table further away in
the file is "uncertain": listed to read, not counted.

It also checks the CURRENT config against the live schema, so it explains an outage after a drop too:
"missing" names a run needs (PII directory mapping, included tables/columns, column expressions);
"stale, fail-safe" names in exclusion, hide or masking lists are listed, not counted.
Read-only; needs config:read on the project (any member). Identifiers and locations only.

  rp --project kampadmin project database check --drop people.city_manual
  rp --project kampadmin project database check KAMPADMIN_PROD_DSN --drop people.email --rename people.a=b

Exit 0 = no exact/likely reference and the live schema has every name a run needs; 1 = references or
missing names (listed); 5 = a live schema or the source scan could not be completed. -o json passes the
raw rows through.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dsn := ""
			if len(args) == 1 {
				dsn = args[0]
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			resp, raw, err := c.DatabaseCheck(e.ctx(), dsn, drops, renames, e.scopeProject())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				if err := e.renderJSONInline(raw); err != nil {
					return err
				}
			} else {
				render.DatabaseCheck(e.out, resp)
			}
			if resp.Blocking() {
				silenceUsage(cmd)
				return &commandError{code: exitUsage, name: "REFERENCES_FOUND", silent: true, message: "references or missing names found"}
			}
			if !resp.Complete() {
				silenceUsage(cmd)
				return &commandError{code: exitServer, name: "CHECK_INCOMPLETE", silent: true, message: "a live schema or the source scan could not be completed"}
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&drops, "drop", nil, "table.column (or table) the migration drops; repeatable")
	cmd.Flags().StringArrayVar(&renames, "rename", nil, "table.old=new (or old_table=new_table) the migration renames; repeatable")
	return cmd
}

// databaseConventionHint is the one-line discovery hint for the implicit registration convention: a
// database is not created through this surface, it exists because its grounding DSN env exists.
const databaseConventionHint = "databases come from grounding env keys `<PROJECT>_<DBKEY>_DSN` " +
	"(register: printf %s \"$DSN\" | rp project env set key=<PROJECT>_<DBKEY>_DSN); " +
	"`rp dev console database list` shows which DSN envs actually exist"

// databaseSetCmd is the generic collection `set` with a databases-specific Long listing the ONE editable
// field, so an agent doesn't have to guess the k=v vocabulary (server: databasesAdapter.update).
func databaseSetCmd(e *env) *cobra.Command {
	cmd := setSubCmd(e, "databases", "dsn")
	cmd.Long = `Update a database (sparse k=v).

Accepted keys:
  description=<text>   one-line description shown to the agent (empty value clears it)

Scope/PII controls live under ` + "`rp project database controls set`" + `, not here. The DSN itself is the
sealed grounding env key ` + "`<PROJECT>_<DBKEY>_DSN`" + ` — set it with ` + "`rp project env set`" + `.`
	return cmd
}

// withDSNHint appends the registration convention to a 404 from a databases get/set, so an unknown dsn
// teaches the caller how databases come into being instead of a bare NOT_FOUND.
func withDSNHint(cmd *cobra.Command) *cobra.Command {
	inner := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		err := inner(c, args)
		var apiErr *client.APIError
		if err != nil && asAPIError(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code != "" {
			clone := *apiErr
			clone.Message = apiErr.Message + "\n  " + databaseConventionHint
			return &clone
		}
		return err
	}
	return cmd
}

// newDatabasePreviewCmd: `rp project database preview <dsn> --tenant … --principal-kind … --principal-id …
// [--table …]` over POST /api/v1/databases/{dsn}/scope-preview — the ONE real per-principal preview. It
// mints the scoped views a real run of (tenant, principal) would see and returns per-table counts + sample
// rows + the compiled predicate. Preview-only (never writes); the principal pair validates together.
func newDatabasePreviewCmd(e *env) *cobra.Command {
	var tenant, principalKind, principalID, table string
	cmd := &cobra.Command{
		Use:   "preview <dsn>",
		Short: "Preview the scoped rows a (tenant, principal) would see",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			kind := strings.TrimSpace(principalKind)
			id := strings.TrimSpace(principalID)
			if (kind == "") != (id == "") {
				return fmt.Errorf("--principal-kind and --principal-id must be provided together (both or neither)")
			}
			body := map[string]any{}
			if t := strings.TrimSpace(tenant); t != "" {
				body["tenant"] = t
			}
			if kind != "" {
				body["principal"] = map[string]any{"kind": kind, "external_id": id}
			}
			if tb := strings.TrimSpace(table); tb != "" {
				body["tables"] = []string{tb}
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			report, raw, err := c.ScopePreview(e.ctx(), args[0], body, e.scopeProject())
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSONInline(raw)
			}
			render.ScopePreview(e.out, report)
			return nil
		},
	}
	cmd.Flags().StringVar(&tenant, "tenant", "", "tenant slug to bind the preview to (omit for a flat/cross-tenant preview)")
	cmd.Flags().StringVar(&principalKind, "principal-kind", "", "principal kind to scope by (e.g. kampadmin_person); requires --principal-id")
	cmd.Flags().StringVar(&principalID, "principal-id", "", "principal external id (the asserted identity); requires --principal-kind")
	cmd.Flags().StringVar(&table, "table", "", "limit the preview to a single view")
	return cmd
}

// newDatabaseControlsCmd: `rp project database controls get|set <dsn>` over GET/PATCH
// /api/v1/databases/{dsn}/controls — a hand-written nested-path call (not a generic collection route).
func newDatabaseControlsCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "controls", Short: "Read or change a database's access controls"}
	cmd.AddCommand(databaseControlsGetCmd(e), databaseControlsSetCmd(e))
	return cmd
}

func databaseControlsGetCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "get <dsn>",
		Short: "Show a database's controls",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			raw, err := c.DatabaseControls(e.ctx(), args[0], e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			return e.renderJSONInline(raw)
		},
	}
}

// databaseControlsSetCmd accepts EITHER a single JSON object arg or k=v pairs (mirrors the action
// --params / collection set ergonomics): a leading "{" is parsed as the whole PATCH body, otherwise the
// args are k=v fields. The server owns the controls whitelist + validation.
func databaseControlsSetCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "set <dsn> <json | k=v…>",
		Short: "Change a database's controls (JSON object or k=v pairs; sparse)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			body, err := parseJSONOrItemArgs(args[1:])
			if err != nil {
				return err
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			raw, err := c.SetDatabaseControls(e.ctx(), args[0], body, e.scopeProject(), e.scopeTenant())
			if err != nil {
				return err
			}
			return e.renderJSONInline(raw)
		},
	}
}
