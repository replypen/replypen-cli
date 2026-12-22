package cli

import (
	"crypto/sha256"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/client"
	"github.com/replypen/replypen-cli/internal/render"
)

// newTenantBudgetCmd: project admins read/change a tenant's recurring monthly AI limit. The server is the
// boundary (project-level admin on every project sharing the cap); the CLI only shapes the request.
func newTenantBudgetCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "budget",
		Short: "List, create or change tenants' monthly AI limits in USD (project admins)",
		Long: "The limit is recurring: it applies from now on, every month, to every tenant listed under\n" +
			"\"shared by\". This month's usage is never reset. `set` on a tenant without a limit creates one,\n" +
			"shared with the same tenant in sibling projects. Removing a limit stays with ReplyPen support.",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "List every tenant's monthly AI limit and this month's usage",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				c, err := e.newClient()
				if err != nil {
					return err
				}
				project, err := hierarchyProject(e, c)
				if err != nil {
					return err
				}
				b, raw, err := c.ListProjectBudgets(e.ctx(), project)
				if err != nil {
					return err
				}
				if e.jsonOut() {
					return e.renderJSON("tenant-budgets-"+project, raw)
				}
				render.TenantBudgets(e.out, b)
				return nil
			},
		},
		&cobra.Command{
			Use:   "get <slug>",
			Short: "Show a tenant's monthly AI limit and this month's usage",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				return tenantBudgetRun(e, args[0], nil)
			},
		},
		tenantBudgetWriteCmd(e, "set", "Set (or create) a tenant's monthly AI limit as an absolute USD amount", false),
		tenantBudgetWriteCmd(e, "add", "Raise (or with a negative amount, lower) a tenant's monthly AI limit by USD", true),
		tenantBudgetGrantCmd(e),
		tenantBudgetFactorCmd(e),
		tenantBudgetCreditsCmd(e),
	)
	return cmd
}

func tenantBudgetCreditsCmd(e *env) *cobra.Command {
	var month string
	cmd := &cobra.Command{
		Use:   "credits [slug]",
		Short: "List the extra monthly AI credit bought or granted (who, when, amount to invoice, totals)",
		Long: "Every purchase made in the embedded chat and every `grant`, newest first, plus totals per tenant and\n" +
			"month: what to invoice, after discounts. Covers sibling projects that share the limit. `by` is the\n" +
			"buyer's id in your own app, or the ReplyPen user who granted it.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			project, err := hierarchyProject(e, c)
			if err != nil {
				return err
			}
			slug := ""
			if len(args) == 1 {
				slug = args[0]
			}
			b, raw, err := c.ListBudgetCredits(e.ctx(), project, month, slug)
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("tenant-budget-credits-"+project, raw)
			}
			render.BudgetCredits(e.out, b)
			return nil
		},
	}
	cmd.Flags().StringVar(&month, "month", "", "only this month, YYYY-MM (default: all)")
	return cmd
}

func tenantBudgetGrantCmd(e *env) *cobra.Command {
	var g client.TenantBudgetGrant
	cmd := &cobra.Command{
		Use:   "grant <slug> --usd <amount> --month <YYYY-MM> --note <why>",
		Short: "Give a tenant extra AI credit for the running month, free unless --discount says otherwise",
		Long: "The credit comes on top of the monthly limit and expires with the month; the limit itself stays. It is\n" +
			"listed by `credits` at its normal price minus the discount. Repeating the same command adds nothing:\n" +
			"a second grant needs another amount or note.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			project, err := hierarchyProject(e, c)
			if err != nil {
				return err
			}
			// The account names the shared limit whichever way the project was given (name, id, sibling).
			before, _, err := c.GetTenantBudgetLimit(e.ctx(), project, args[0])
			if err != nil {
				return err
			}
			g.RequestID = grantRequestID(before.Account, g)
			l, raw, err := c.GrantTenantBudgetCredit(e.ctx(), project, args[0], g)
			if err != nil {
				return err
			}
			if e.jsonOut() {
				return e.renderJSON("tenant-budget-"+args[0], raw)
			}
			render.TenantBudget(e.out, project+"/"+args[0], l)
			return nil
		},
	}
	f := cmd.Flags()
	f.Float64Var(&g.CreditUSD, "usd", 0, "credit in USD of LLM cost (what the limit gains), at most 2 decimals")
	f.IntVar(&g.DiscountPercent, "discount", 100, "percent of the price that is waived, 0 to 100")
	f.StringVar(&g.Note, "note", "", "why, for whoever reads the billing list")
	f.StringVar(&g.Month, "month", "", "the running budget month, YYYY-MM; any other month is refused")
	for _, name := range []string{"usd", "note", "month"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

// grantRequestID is the same for the same grant, so repeating a command whose answer got lost is safe.
func grantRequestID(account string, g client.TenantBudgetGrant) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%q %q %.2f %d %q", account, g.Month, g.CreditUSD, g.DiscountPercent, g.Note))
	h[6], h[8] = h[6]&0x0f|0x80, h[8]&0x3f|0x80 // UUIDv8, RFC variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func tenantBudgetFactorCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "factor [n]",
		Short: "Show or set what customers pay for extra AI credit per unit of LLM cost (project-wide)",
		Long: "Limits count bare LLM cost; the factor pays for everything around it. At 3, EUR 30 adds $10 to the\n" +
			"month's limit. A new factor applies to credit sold or granted from now on; every row in `credits`\n" +
			"keeps the factor it was sold at.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			project, err := hierarchyProject(e, c)
			if err != nil {
				return err
			}
			var b *client.ProjectBudgets
			if len(args) == 1 {
				n, perr := strconv.ParseFloat(args[0], 64)
				if perr != nil {
					return fmt.Errorf("factor must be a number, got %q", args[0])
				}
				b, _, err = c.SetProjectCreditFactor(e.ctx(), project, n)
			} else {
				b, _, err = c.ListProjectBudgets(e.ctx(), project)
			}
			if err != nil {
				return err
			}
			if b.CreditFactor == 0 {
				return fmt.Errorf("this ReplyPen version has no credit factor yet")
			}
			if e.jsonOut() {
				return e.renderJSON("credit-factor-"+project, fmt.Appendf(nil, `{"credit_factor":%g}`, b.CreditFactor))
			}
			render.CreditFactor(e.out, project, b)
			return nil
		},
	}
}

func tenantBudgetWriteCmd(e *env, verb, short string, delta bool) *cobra.Command {
	var usd float64
	cmd := &cobra.Command{
		Use:   verb + " <slug> --usd <amount>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("usd") {
				return fmt.Errorf("--usd <amount> is required")
			}
			patch := client.TenantBudgetPatch{MonthlyUSD: &usd}
			if delta {
				patch = client.TenantBudgetPatch{AddUSD: &usd}
			}
			return tenantBudgetRun(e, args[0], &patch)
		},
	}
	cmd.Flags().Float64Var(&usd, "usd", 0, "amount in USD, at most 2 decimals")
	return cmd
}

func tenantBudgetRun(e *env, slug string, patch *client.TenantBudgetPatch) error {
	c, err := e.newClient()
	if err != nil {
		return err
	}
	project, err := hierarchyProject(e, c)
	if err != nil {
		return err
	}
	var l *client.TenantBudgetLimit
	var raw []byte
	if patch == nil {
		l, raw, err = c.GetTenantBudgetLimit(e.ctx(), project, slug)
	} else {
		l, raw, err = c.PatchTenantBudgetLimit(e.ctx(), project, slug, *patch)
	}
	if err != nil {
		return err
	}
	if e.jsonOut() {
		return e.renderJSON("tenant-budget-"+slug, raw)
	}
	render.TenantBudget(e.out, project+"/"+slug, l)
	return nil
}
