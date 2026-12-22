package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTenantBudgetCommands pins the wire shape (path, method, exactly-one body key incl. a negative add)
// and the plain-text view that says the limit is recurring and shared.
func TestTenantBudgetCommands(t *testing.T) {
	const resp = `{"metered":true,"account":"kampadmin:heyo","monthly_usd":125.5,"used_percent":37,"paused":false,"resets_at":"2026-10-31T23:00:00Z","tenants":["kampadmin-support/heyo","kampadmin/heyo"]}`
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		if r.URL.Path == "/api/v1/whoami" {
			_, _ = w.Write([]byte(`{"project":{"name":"kampadmin-support"}}`))
			return
		}
		method, path, body = r.Method, r.URL.Path, readBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/projects/kampadmin-support/ai-budgets" {
			_, _ = w.Write([]byte(`{"tenants":[` + strings.Replace(resp, "{", `{"tenant":"heyo",`, 1) + `,{"tenant":"impact","metered":false,"monthly_usd":null,"used_percent":null,"paused":false,"resets_at":"2026-10-31T23:00:00Z","tenants":[]}]}`))
			return
		}
		_, _ = w.Write([]byte(resp))
	}))
	defer srv.Close()

	for _, tc := range []struct {
		args       []string
		method     string
		body       string
		wantOutput string
	}{
		{[]string{"get", "heyo"}, http.MethodGet, "", "limit      $125.50 per month (recurring)"},
		{[]string{"set", "heyo", "--usd", "125.50"}, http.MethodPatch, `{"monthly_usd":125.5}`, "shared by  kampadmin-support/heyo, kampadmin/heyo"},
		{[]string{"add", "heyo", "--usd", "-10"}, http.MethodPatch, `{"add_usd":-10}`, "used       37% this month, resets 1 Nov 2026"},
	} {
		e, out, _ := newTestEnv(t, srv, "table")
		args := append([]string{"project", "tenant", "budget"}, tc.args...)
		if err := run(t, e, args...); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if method != tc.method || path != "/api/v1/projects/kampadmin-support/tenants/heyo/ai-budget/limit" || strings.TrimSpace(body) != tc.body {
			t.Fatalf("%v sent %s %s %q", tc.args, method, path, body)
		}
		if !strings.Contains(out.String(), tc.wantOutput) {
			t.Fatalf("%v output:\n%s\nwant %q", tc.args, out.String(), tc.wantOutput)
		}
	}

	e, out, _ := newTestEnv(t, srv, "table")
	if err := run(t, e, "project", "tenant", "budget", "ls"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "heyo") || !strings.Contains(s, "$125.50") || !strings.Contains(s, "impact") || !strings.Contains(s, "none") {
		t.Fatalf("ls output:\n%s", s)
	}

	e, _, _ = newTestEnv(t, srv, "table")
	if err := run(t, e, "project", "tenant", "budget", "add", "heyo"); err == nil || !strings.Contains(err.Error(), "--usd") {
		t.Fatalf("missing --usd err = %v", err)
	}
}

// grant is free by default, names its reason and month, and repeats under one request id.
func TestTenantBudgetGrant(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			_, _ = w.Write([]byte(`{"project":{"name":"kampadmin-support"}}`))
			return
		}
		if r.Method == http.MethodPost {
			bodies = append(bodies, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(readBody(t, r)))
		}
		_, _ = w.Write([]byte(`{"metered":true,"account":"kampadmin:heyo","monthly_usd":83.34,"extra_usd":40,"used_percent":71,"resets_at":"2026-12-31T23:00:00Z","tenants":["kampadmin/heyo"]}`))
	}))
	defer srv.Close()
	grant := func(extra ...string) string {
		t.Helper()
		e, out, _ := newTestEnv(t, srv, "table")
		if err := run(t, e, append([]string{"project", "tenant", "budget", "grant", "heyo", "--usd", "40", "--month", "2026-12", "--note", "limit back to normal"}, extra...)...); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := grant(); !strings.Contains(s, "+$40.00 credit for this month only") {
		t.Fatalf("output:\n%s", s)
	}
	grant()
	grant("--discount", "50")
	const want = `POST /api/v1/projects/kampadmin-support/tenants/heyo/ai-budget/credits {"credit_usd":40,"discount_percent":100,"note":"limit back to normal","month":"2026-12","request_id":"`
	if !strings.HasPrefix(bodies[0], want) || bodies[0] != bodies[1] {
		t.Fatalf("sent\n%s\n%s", bodies[0], bodies[1])
	}
	if id := func(b string) string { return b[strings.Index(b, "request_id"):] }; id(bodies[0]) == id(bodies[2]) {
		t.Fatal("another discount reused the request id")
	}
	e, _, _ := newTestEnv(t, srv, "table")
	if err := run(t, e, "project", "tenant", "budget", "grant", "heyo", "--usd", "40", "--month", "2026-12"); err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("missing note err = %v", err)
	}
}

// factor shows and sets the project's price per unit of LLM cost.
func TestTenantBudgetFactor(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			_, _ = w.Write([]byte(`{"project":{"name":"kampadmin-support"}}`))
			return
		}
		got = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(readBody(t, r))
		_, _ = w.Write([]byte(`{"credit_factor":4,"tenants":[]}`))
	}))
	defer srv.Close()
	for want, args := range map[string][]string{
		"GET /api/v1/projects/kampadmin-support/ai-budgets":                       {"factor"},
		`PATCH /api/v1/projects/kampadmin-support/ai-budgets {"credit_factor":4}`: {"factor", "4"},
	} {
		e, out, _ := newTestEnv(t, srv, "table")
		if err := run(t, e, append([]string{"project", "tenant", "budget"}, args...)...); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(got) != want || !strings.Contains(out.String(), "x4 its LLM cost (EUR 100 adds $25.00") {
			t.Fatalf("%v sent %q:\n%s", args, got, out.String())
		}
	}
}

// credits filters server-side and passes the raw report through as JSON (what billing scripts read).
func TestTenantBudgetCredits(t *testing.T) {
	const resp = `{"totals":[{"month":"2026-12","account":"kampadmin:heyo","tenant":"heyo","amount":60,"currency":"EUR","purchases":2}],"credits":[{"id":"c1","at":"2026-12-22T10:00:00Z","month":"2026-12","account":"kampadmin:heyo","project":"kampadmin-support","tenant":"heyo","amount":50,"currency":"EUR","credit_usd":16.67,"credit_factor":3,"discount_percent":0,"note":"","by":{"kind":"kampadmin_admin","external_id":"u1"}}]}`
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			_, _ = w.Write([]byte(`{"project":{"name":"kampadmin-support"}}`))
			return
		}
		got = r.Method + " " + r.URL.String()
		_, _ = w.Write([]byte(resp))
	}))
	defer srv.Close()

	e, out, _ := newTestEnv(t, srv, "table")
	if err := run(t, e, "project", "tenant", "budget", "credits", "heyo", "--month", "2026-12"); err != nil {
		t.Fatal(err)
	}
	if want := "GET /api/v1/projects/kampadmin-support/ai-budgets/credits?month=2026-12&tenant=heyo"; got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
	if s := out.String(); !strings.Contains(s, "EUR 60.00") || !strings.Contains(s, "x3") || !strings.Contains(s, "kampadmin_admin u1") {
		t.Fatalf("table:\n%s", s)
	}
	e, out, _ = newTestEnv(t, srv, "json")
	if err := run(t, e, "project", "tenant", "budget", "credits"); err != nil {
		t.Fatal(err)
	}
	if got != "GET /api/v1/projects/kampadmin-support/ai-budgets/credits" || !strings.Contains(out.String(), `"purchases"`) {
		t.Fatalf("json: %s\n%s", got, out.String())
	}
}
