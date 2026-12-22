package render

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	_ "time/tzdata" // Brussels zone even where the OS ships no zoneinfo

	"github.com/replypen/replypen-cli/internal/client"
)

// TenantBudget renders the project-admin view of one tenant's monthly AI limit.
func TenantBudget(w io.Writer, tenant string, l *client.TenantBudgetLimit) {
	resets := budgetResetDate(l.ResetsAt)
	_, _ = fmt.Fprintf(w, "tenant     %s\n", tenant)
	if !l.Metered || l.MonthlyUSD == nil {
		_, _ = fmt.Fprintln(w, "limit      none (create one: rp project tenant budget set <slug> --usd <amount>)")
		return
	}
	_, _ = fmt.Fprintf(w, "account    %s\n", l.Account)
	_, _ = fmt.Fprintf(w, "limit      $%.2f per month (recurring)\n", *l.MonthlyUSD)
	if l.ExtraUSD > 0 {
		_, _ = fmt.Fprintf(w, "extra      +$%.2f credit for this month only\n", l.ExtraUSD)
	}
	if l.UsedPercent != nil {
		_, _ = fmt.Fprintf(w, "used       %d%% this month, resets %s\n", *l.UsedPercent, resets)
	}
	paused := "no"
	if l.Paused {
		paused = "yes: no new AI work until the limit is raised or the month resets"
	}
	_, _ = fmt.Fprintf(w, "paused     %s\n", paused)
	_, _ = fmt.Fprintf(w, "shared by  %s\n", strings.Join(l.Tenants, ", "))
}

// TenantBudgets renders every tenant's limit in one project.
func TenantBudgets(w io.Writer, b *client.ProjectBudgets) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "TENANT\tLIMIT/MONTH\tUSED\tPAUSED\tSHARED BY")
	for _, r := range b.Tenants {
		if !r.Metered || r.MonthlyUSD == nil {
			_, _ = fmt.Fprintf(tw, "%s\tnone\t-\t-\t-\n", r.Tenant)
			continue
		}
		used, paused := "-", "no"
		if r.UsedPercent != nil {
			used = fmt.Sprintf("%d%%", *r.UsedPercent)
		}
		if r.Paused {
			paused = "yes"
		}
		_, _ = fmt.Fprintf(tw, "%s\t$%.2f\t%s\t%s\t%s\n", r.Tenant, *r.MonthlyUSD, used, paused, strings.Join(r.Tenants, ", "))
	}
	_ = tw.Flush()
}

// CreditFactor says what a project's customers pay for extra credit.
func CreditFactor(w io.Writer, project string, b *client.ProjectBudgets) {
	_, _ = fmt.Fprintf(w, "%s: extra credit costs x%g its LLM cost (EUR 100 adds $%.2f to the month's limit)\n", project, b.CreditFactor, 100/b.CreditFactor)
}

// BudgetCredits renders the totals to invoice, then each purchase or grant.
func BudgetCredits(w io.Writer, b *client.BudgetCredits) {
	if len(b.Credits) == 0 {
		_, _ = fmt.Fprintln(w, "no extra credit bought")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "MONTH\tTENANT\tTO INVOICE\tLLM COST\tROWS")
	for _, t := range b.Totals {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s %.2f\t$%.2f\t%d\n", t.Month, t.Tenant, t.Currency, t.Amount, t.CreditUSD, t.Purchases)
	}
	_, _ = fmt.Fprintln(tw, "\nAT\tTENANT\tLLM COST\tFACTOR\tDISCOUNT\tTO INVOICE\tBY\tNOTE")
	for _, c := range b.Credits {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t$%.2f\tx%g\t%d%%\t%s %.2f\t%s %s\t%s\n", c.At, c.Tenant, c.CreditUSD, c.CreditFactor, c.DiscountPercent, c.Currency, c.Amount, c.By.Kind, c.By.ExternalID, c.Note)
	}
	_ = tw.Flush()
}

func budgetResetDate(raw string) string {
	resets := raw
	// The budget month is Europe/Brussels; in UTC the reset instant falls on the previous day.
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		if loc, err := time.LoadLocation("Europe/Brussels"); err == nil {
			t = t.In(loc)
		}
		resets = t.Format("2 Jan 2006")
	}
	return resets
}
