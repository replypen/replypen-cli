package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// TenantBudgetLimit is GET|PATCH /api/v1/projects/{p}/tenants/{t}/ai-budget/limit: the project-admin view
// of a tenant's recurring monthly AI limit. Field names match the server's tenantbudget.Limit.
type TenantBudgetLimit struct {
	Metered     bool     `json:"metered"`
	Account     string   `json:"account,omitempty"`
	MonthlyUSD  *float64 `json:"monthly_usd"`
	ExtraUSD    float64  `json:"extra_usd"` // bought for this month only; used_percent counts it
	UsedPercent *int     `json:"used_percent"`
	Paused      bool     `json:"paused"`
	ResetsAt    string   `json:"resets_at"`
	Tenants     []string `json:"tenants"`
}

// TenantBudgetPatch is exactly one of MonthlyUSD (absolute) or AddUSD (signed delta).
type TenantBudgetPatch struct {
	MonthlyUSD *float64 `json:"monthly_usd,omitempty"`
	AddUSD     *float64 `json:"add_usd,omitempty"`
}

func (c *Client) GetTenantBudgetLimit(ctx context.Context, project, tenant string) (*TenantBudgetLimit, json.RawMessage, error) {
	path, err := projectTreePath(project, tenant, "/ai-budget/limit")
	if err != nil {
		return nil, nil, err
	}
	return fetchBoth[TenantBudgetLimit](ctx, c, http.MethodGet, path, nil)
}

// PatchTenantBudgetLimit is never auto-retried by the transport (non-idempotent add).
func (c *Client) PatchTenantBudgetLimit(ctx context.Context, project, tenant string, patch TenantBudgetPatch) (*TenantBudgetLimit, json.RawMessage, error) {
	path, err := projectTreePath(project, tenant, "/ai-budget/limit")
	if err != nil {
		return nil, nil, err
	}
	return fetchBoth[TenantBudgetLimit](ctx, c, http.MethodPatch, path, patch)
}

// TenantBudgetGrant is POST …/ai-budget/credits: credit for the running month at a discount (100 = free).
// The same RequestID grants once, so a lost answer is safe to repeat.
type TenantBudgetGrant struct {
	CreditUSD       float64 `json:"credit_usd"`
	DiscountPercent int     `json:"discount_percent"`
	Note            string  `json:"note"`
	Month           string  `json:"month"`
	RequestID       string  `json:"request_id"`
}

func (c *Client) GrantTenantBudgetCredit(ctx context.Context, project, tenant string, grant TenantBudgetGrant) (*TenantBudgetLimit, json.RawMessage, error) {
	path, err := projectTreePath(project, tenant, "/ai-budget/credits")
	if err != nil {
		return nil, nil, err
	}
	return fetchBoth[TenantBudgetLimit](ctx, c, http.MethodPost, path, grant)
}

// ProjectBudgets is GET /api/v1/projects/{p}/ai-budgets: every non-archived tenant with its limit.
type ProjectBudgets struct {
	// CreditFactor is what customers pay for extra credit per unit of LLM cost.
	CreditFactor float64           `json:"credit_factor"`
	Tenants      []TenantBudgetRow `json:"tenants"`
}

// TenantBudgetRow is one ProjectBudgets entry (the server embeds the limit fields beside tenant).
type TenantBudgetRow struct {
	Tenant string `json:"tenant"`
	TenantBudgetLimit
}

func (c *Client) ListProjectBudgets(ctx context.Context, project string) (*ProjectBudgets, json.RawMessage, error) {
	path, err := projectTreePath(project, "", "/ai-budgets")
	if err != nil {
		return nil, nil, err
	}
	return fetchBoth[ProjectBudgets](ctx, c, http.MethodGet, path, nil)
}

// SetProjectCreditFactor is PATCH /api/v1/projects/{p}/ai-budgets: for credit sold from now on.
func (c *Client) SetProjectCreditFactor(ctx context.Context, project string, factor float64) (*ProjectBudgets, json.RawMessage, error) {
	path, err := projectTreePath(project, "", "/ai-budgets")
	if err != nil {
		return nil, nil, err
	}
	return fetchBoth[ProjectBudgets](ctx, c, http.MethodPatch, path, map[string]float64{"credit_factor": factor})
}

// BudgetCredits is GET /api/v1/projects/{p}/ai-budgets/credits: the extra monthly AI credit tenant admins
// agreed to pay for, or a project admin granted at a discount. Field names match the server's tenantbudget.CreditReport.
type BudgetCredits struct {
	Totals []struct {
		Month     string  `json:"month"`
		Account   string  `json:"account"`
		Tenant    string  `json:"tenant"`
		Amount    float64 `json:"amount"`
		Currency  string  `json:"currency"`
		Purchases int     `json:"purchases"`
		CreditUSD float64 `json:"credit_usd"` // LLM cost
	} `json:"totals"`
	Credits []struct {
		ID        string  `json:"id"`
		At        string  `json:"at"`
		Month     string  `json:"month"`
		Account   string  `json:"account"`
		Project   string  `json:"project"`
		Tenant    string  `json:"tenant"`
		Amount    float64 `json:"amount"` // to invoice, after the discount
		Currency  string  `json:"currency"`
		CreditUSD float64 `json:"credit_usd"` // LLM cost

		CreditFactor    float64 `json:"credit_factor"`
		DiscountPercent int     `json:"discount_percent"`
		Note            string  `json:"note"`
		By              struct {
			Kind       string `json:"kind"`
			ExternalID string `json:"external_id"`
		} `json:"by"`
	} `json:"credits"`
}

// ListBudgetCredits filters by month (YYYY-MM) and tenant slug; empty = all.
func (c *Client) ListBudgetCredits(ctx context.Context, project, month, tenant string) (*BudgetCredits, json.RawMessage, error) {
	path, err := projectTreePath(project, "", "/ai-budgets/credits")
	if err != nil {
		return nil, nil, err
	}
	q := url.Values{}
	if month != "" {
		q.Set("month", month)
	}
	if tenant != "" {
		q.Set("tenant", tenant)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return fetchBoth[BudgetCredits](ctx, c, http.MethodGet, path, nil)
}
