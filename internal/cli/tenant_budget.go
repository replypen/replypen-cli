package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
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
		tenantBudgetCorrectCmd(e),
		tenantBudgetVoidCmd(e),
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
			"month: what to invoice, after discounts and agreed prices. Voided rows stay listed at 0, outside the\n" +
			"totals. Covers sibling projects that share the limit. `by` is the buyer's id in your own app, or the\n" +
			"ReplyPen user who granted it. `correct` and `void` take the row's id.",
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
	var price budgetPriceFlags
	cmd := &cobra.Command{
		Use:   "grant <slug> --usd <amount> --month <YYYY-MM> --note <why>",
		Short: "Add extra AI credit for one month: free, at a --discount, or at the exact --price agreed",
		Long: "The credit comes on top of the monthly limit and expires with its month; the limit itself stays. Give\n" +
			"the running month or one of the next 12: an agreement for several months is one grant per month.\n" +
			"`credits` lists it with the amount to invoice. Repeating the same command adds nothing: a second\n" +
			"grant needs another amount or note. Fix a mistake with `correct` or `void`.",
		Example: "  # EUR 150 for January, covering $81.08 of LLM cost\n" +
			"  rp project tenant budget grant acme --usd 81.08 --price 150 --month 2027-01 --note \"agreed by mail\"",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			project, err := hierarchyProject(e, c)
			if err != nil {
				return err
			}
			free := 100
			g.DiscountPercent = &free
			price.apply(cmd, &g)
			return sendBudgetGrant(e, c, project, args[0], g)
		},
	}
	f := cmd.Flags()
	f.Float64Var(&g.CreditUSD, "usd", 0, "credit in USD of LLM cost (what the limit gains), at most 2 decimals")
	price.register(cmd, "percent of the list price that is waived, 0 to 100 (default 100 = free)")
	f.StringVar(&g.Note, "note", "", "why, for whoever reads the billing list")
	f.StringVar(&g.Month, "month", "", "budget month, YYYY-MM: the running one or one of the next 12")
	for _, name := range []string{"usd", "note", "month"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func tenantBudgetCorrectCmd(e *env) *cobra.Command {
	var g client.TenantBudgetGrant
	var price budgetPriceFlags
	cmd := &cobra.Command{
		Use:   "correct <credit-id> --note <why>",
		Short: "Correct one extra-credit row: what you don't name stays, the old row stays listed as voided",
		Long: "Takes the id from `credits`. The new row keeps the month and factor of the old one, also when that month\n" +
			"is over, and replaces it in one step: the limit never dips and nothing is invoiced twice. Lowering --usd\n" +
			"so far that the tenant stops at once is refused unless you add --allow-pause.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("usd") && !cmd.Flags().Changed("price") && !cmd.Flags().Changed("discount") {
				return fmt.Errorf("nothing to correct: give --usd, --price or --discount")
			}
			c, err := e.newClient()
			if err != nil {
				return err
			}
			project, err := hierarchyProject(e, c)
			if err != nil {
				return err
			}
			b, _, err := c.ListBudgetCredits(e.ctx(), project, "", "")
			if err != nil {
				return err
			}
			i := slices.IndexFunc(b.Credits, func(r client.BudgetCredit) bool { return r.ID == args[0] })
			if i < 0 {
				return fmt.Errorf("no credit row %s in %s (ids: rp project tenant budget credits)", args[0], project)
			}
			old := b.Credits[i]
			g.Replaces, g.Month = old.ID, old.Month
			if !cmd.Flags().Changed("usd") {
				g.CreditUSD = old.CreditUSD
			}
			if g.AgreedAmount = old.AgreedAmount; g.AgreedAmount == nil {
				g.DiscountPercent = &old.DiscountPercent
			}
			price.apply(cmd, &g)
			// The row may be a sibling project's, under another slug there: the shared account names ours.
			all, _, err := c.ListProjectBudgets(e.ctx(), project)
			if err != nil {
				return err
			}
			i = slices.IndexFunc(all.Tenants, func(t client.TenantBudgetRow) bool { return t.Account == old.Account })
			if i < 0 {
				return fmt.Errorf("no active tenant in %s shares the limit %s any more; `void` still works", project, old.Account)
			}
			return sendBudgetGrant(e, c, project, all.Tenants[i].Tenant, g)
		},
	}
	f := cmd.Flags()
	f.Float64Var(&g.CreditUSD, "usd", 0, "new credit in USD of LLM cost (default: as it was)")
	price.register(cmd, "new percent of the list price that is waived, 0 to 100 (default: as it was)")
	f.StringVar(&g.Note, "note", "", "why, stored on the new row and on the voided one")
	f.BoolVar(&g.AllowPause, "allow-pause", false, "go ahead when this stops the tenant's AI at once")
	_ = cmd.MarkFlagRequired("note")
	return cmd
}

func tenantBudgetVoidCmd(e *env) *cobra.Command {
	var note string
	var allowPause bool
	cmd := &cobra.Command{
		Use:   "void <credit-id> --note <why>",
		Short: "Remove one extra-credit row from the limit and the invoice; it stays listed as voided",
		Long: "Takes the id from `credits`. Refused when it would stop the tenant at once, with the usage before and\n" +
			"after; add --allow-pause to do it anyway. Repeating it changes nothing.",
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
			v, raw, err := c.VoidBudgetCredit(e.ctx(), project, args[0], note, allowPause)
			if err != nil {
				return pauseHint(err)
			}
			if e.jsonOut() {
				return e.renderJSON("tenant-budget-void-"+args[0], raw)
			}
			render.VoidedBudgetCredit(e.out, v)
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "why, kept on the voided row")
	cmd.Flags().BoolVar(&allowPause, "allow-pause", false, "go ahead when this stops the tenant's AI at once")
	_ = cmd.MarkFlagRequired("note")
	return cmd
}

// budgetPriceFlags is the price of a credit row: a discount on the list price, or the exact amount.
type budgetPriceFlags struct {
	price    float64
	discount int
}

func (p *budgetPriceFlags) register(cmd *cobra.Command, discountUsage string) {
	cmd.Flags().Float64Var(&p.price, "price", 0, "exact amount to invoice in EUR, at most the list price (--usd x `factor`)")
	cmd.Flags().IntVar(&p.discount, "discount", 0, discountUsage)
	cmd.MarkFlagsMutuallyExclusive("price", "discount")
}

// apply overrides g's price with the flag that was given, if any.
func (p *budgetPriceFlags) apply(cmd *cobra.Command, g *client.TenantBudgetGrant) {
	switch {
	case cmd.Flags().Changed("price"):
		g.AgreedAmount, g.DiscountPercent = &p.price, nil
	case cmd.Flags().Changed("discount"):
		g.AgreedAmount, g.DiscountPercent = nil, &p.discount
	}
}

func sendBudgetGrant(e *env, c *client.Client, project, slug string, g client.TenantBudgetGrant) error {
	// The account names the shared limit whichever way the project was given (name, id, sibling).
	before, _, err := c.GetTenantBudgetLimit(e.ctx(), project, slug)
	if err != nil {
		return err
	}
	g.RequestID = grantRequestID(before.Account, g)
	l, raw, err := c.GrantTenantBudgetCredit(e.ctx(), project, slug, g)
	if err != nil {
		return pauseHint(err)
	}
	if e.jsonOut() {
		return e.renderJSON("tenant-budget-"+slug, raw)
	}
	render.TenantBudget(e.out, project+"/"+slug, l)
	if g.AgreedAmount != nil {
		_, _ = fmt.Fprintf(e.out, "to invoice EUR %.2f for %s\n", *g.AgreedAmount, g.Month)
	}
	return nil
}

// pauseHint names the flag behind the server's allow_pause.
func pauseHint(err error) error {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code == "CREDIT_WOULD_PAUSE" {
		return fmt.Errorf("%w (flag: --allow-pause)", err)
	}
	return err
}

// grantRequestID is the same for the same grant, so repeating a command whose answer got lost is safe.
func grantRequestID(account string, g client.TenantBudgetGrant) string {
	var price string
	if g.AgreedAmount != nil {
		price = fmt.Sprintf("eur %.2f", *g.AgreedAmount)
	} else {
		price = strconv.Itoa(*g.DiscountPercent)
	}
	key := fmt.Appendf(nil, "%q %q %.2f %s %q", account, g.Month, g.CreditUSD, price, g.Note)
	if g.Replaces != "" { // a plain grant's key never changes shape: a retry from another rp version must match
		key = fmt.Appendf(key, " %s", g.Replaces)
	}
	h := sha256.Sum256(key)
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
