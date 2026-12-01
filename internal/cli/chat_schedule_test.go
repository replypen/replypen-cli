package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const schedBase = "/api/v1/projects/alpha/tenants/north/chat/dashboard/schedules"

func TestChatScheduleListEditRun(t *testing.T) {
	mux := http.NewServeMux()
	chatTestProjects(mux)
	mux.HandleFunc("GET "+schedBase, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		_, _ = w.Write([]byte(`{"enabled":true,"schedules":[{"id":"s1","title":"Daily refresh","state":"active","next_run_at":"2026-12-02T05:00:00Z","last_run":{"scheduled_for":"2026-12-01T05:00:00Z","state":"done"}}],"shared":[{"id":"x1","title":"Refresh offer","state":"active","next_run_at":null,"managed_by":"ReplyPen","last_run":null}]}`))
	})
	var patch map[string]any
	mux.HandleFunc("POST "+schedBase+"/s1", func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		_ = json.NewDecoder(r.Body).Decode(&patch)
		_, _ = w.Write([]byte(`{"schedule":{"id":"s1"}}`))
	})
	ran := false
	mux.HandleFunc("POST "+schedBase+"/s1/run", func(w http.ResponseWriter, r *http.Request) {
		ran = true
		_, _ = w.Write([]byte(`{"run":{"id":"o1","state":"running"}}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { t.Fatalf("unexpected %s %s", r.Method, r.URL.String()) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e, out, _ := newTestEnv(t, srv, "table")
	if err := run(t, e, "--project", "alpha", "--tenant", "north", "project", "chat", "schedule", "ls"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "s1  active  next 2026-12-02T05:00:00Z  last 2026-12-01T05:00:00Z done  Daily refresh") {
		t.Fatalf("ls output = %q", got)
	}
	if got := out.String(); !strings.Contains(got, "scheduled by others (read-only):\nx1  active  next -  last -  Refresh offer  (managed by ReplyPen)") {
		t.Fatalf("ls shared output = %q", got)
	}

	e, _, _ = newTestEnv(t, srv, "json")
	if err := run(t, e, "--project", "alpha", "--tenant", "north", "project", "chat", "schedule", "edit", "s1", "--prompt", "Ververs het aanbod", "--disable"); err != nil {
		t.Fatal(err)
	}
	if patch["prompt"] != "Ververs het aanbod" || patch["enabled"] != false || len(patch) != 2 {
		t.Fatalf("patch = %v (unset flags must not be sent)", patch)
	}

	e, _, _ = newTestEnv(t, srv, "json")
	if err := run(t, e, "--project", "alpha", "--tenant", "north", "project", "chat", "schedule", "run", "s1"); err != nil || !ran {
		t.Fatalf("run: err=%v ran=%v", err, ran)
	}
}

func TestChatScheduleEditRejectsEmptyAndBadRules(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.NotFound(w, nil)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"edit", "s1"}, "nothing to change"},
		{[]string{"edit", "s1", "--rules", "06:00"}, "--rules must be"},
		{[]string{"edit", "s1", "--enable", "--disable"}, "not both"},
	} {
		e, _, _ := newTestEnv(t, srv, "json")
		full := append([]string{"project", "chat", "schedule"}, tc.args...)
		err := run(t, e, full...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	if requests != 0 {
		t.Fatalf("validation errors sent %d requests", requests)
	}
}
