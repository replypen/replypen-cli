package cli

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const chatID = "9f8e7d6c-1111-4222-8333-444455556666"

// dashboardChatServer serves one conversation in project acme; every other project or id is a 404.
func dashboardChatServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	paths := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		if r.URL.Path == "/api/v1/projects" { // the client's own check that the login can see the project
			_, _ = w.Write([]byte(`{"projects":[{"id":"p1","name":"acme"}]}`))
			return
		}
		*paths = append(*paths, r.URL.String())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/projects/acme/sessions/"+chatID+"/transcript"),
			strings.HasSuffix(r.URL.Path, "/projects/acme/tenants/north/sessions/"+chatID+"/transcript"):
			_, _ = w.Write([]byte(`{"session":{"session_id":"` + chatID + `","title":"Rules"},"files":[],"messages":[
				{"id":"a","role":"user","seq":1,"parts":[{"type":"text","text":"first question"}]},
				{"id":"b","role":"assistant","seq":2,"parts":[{"type":"text","text":"second answer"},{"type":"data-settings-change","data":{"key":"some.setting","proposed_value":{"on":["x"]}}}]}]}`))
		case strings.Contains(r.URL.Path, "/threads/"+chatID+"/trace"):
			_, _ = w.Write([]byte(`{"id":"` + chatID + `","threads":[],"runs":[{"run_id":"run-1","status":"done","outcome":"answered","created_at":"2026-01-01T00:00:00Z"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"UNKNOWN_SESSION","message":"no such session"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, paths
}

// A chat link copied from the address bar writes the same pair as a share link: messages in order, the
// card's own content in the full file, runs drillable with the reader's login.
func TestRunInspectDashboardChat(t *testing.T) {
	t.Setenv("RC_TENANT", "south") // ambient context must not reach a link's output or drill command
	for path, want := range map[string]struct{ placement, drill string }{
		"/projects/acme/chat?thread=" + chatID:               {"project: acme\n", "rp run debug run-1 --project acme --scope project`"},
		"/projects/acme/tenants/north/chat?thread=" + chatID: {"project: acme\ntenant: north\n", "rp run debug run-1 --project acme --tenant north`"},
	} {
		placement, drill := want.placement, want.drill
		srv, paths := dashboardChatServer(t)
		e, out, _ := newTestEnv(t, srv, "table")
		dir := t.TempDir()
		if err := run(t, e, "run", "inspect", srv.URL+path, "--out-dir", dir); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		index, full := filepath.Join(dir, "session-"+chatID+".md"), filepath.Join(dir, "session-"+chatID+".full.md")
		want := "kind: chat-session\n" + placement + "index: " + index + "\nfull: " + full + "\nsession: " + chatID + "\nmessages: 2\nruns: 1\n"
		if out.String() != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", out.String(), want)
		}
		body, _ := os.ReadFile(full)
		q, a, card := strings.Index(string(body), "first question"), strings.Index(string(body), "second answer"), strings.Index(string(body), `"proposed_value"`)
		if q < 0 || a < q || card < a {
			t.Fatalf("full file out of order or without the card:\n%s", body)
		}
		idx, _ := os.ReadFile(index)
		if !strings.Contains(string(idx), drill) || strings.Contains(string(idx), "proposed_value") {
			t.Fatalf("index wants the drill command and no card bodies:\n%s", idx)
		}
		for _, p := range *paths {
			if !strings.Contains(p, "acme") {
				t.Fatalf("request without the link's project: %s", p)
			}
		}
	}
}

func TestRunInspectDashboardChatRefusals(t *testing.T) {
	cases := []struct {
		name, path, want string
		args             []string
		requests         bool
	}{
		{name: "no conversation", path: "/projects/acme/chat", want: "names no conversation"},
		{name: "new chat", path: "/projects/acme/chat?thread=new", want: "names no conversation"},
		{name: "other project", path: "/projects/other/chat?thread=" + chatID, want: "unknown project"},
		{name: "unknown id", path: "/projects/acme/chat?thread=00000000-0000-4000-8000-000000000000", want: "no such session", requests: true},
		{name: "contradicting flag", path: "/projects/acme/chat?thread=" + chatID, args: []string{"--project", "other"}, want: "contradicts the link"},
		{name: "not a chat page", path: "/projects/acme/rules?thread=" + chatID, want: "not a ReplyPen link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, paths := dashboardChatServer(t)
			e, _, _ := newTestEnv(t, srv, "table")
			err := run(t, e, append([]string{"run", "inspect", srv.URL + tc.path, "--out-dir", t.TempDir()}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if !tc.requests && len(*paths) != 0 {
				t.Fatalf("sent %v before refusing", *paths)
			}
		})
	}
}

// The link's host must be the login's own: the same id on another deployment is another conversation.
func TestRunInspectDashboardChatOtherHost(t *testing.T) {
	srv, paths := dashboardChatServer(t)
	e, _, _ := newTestEnv(t, srv, "table")
	err := run(t, e, "run", "inspect", "https://staging.replypen.com/projects/acme/chat?thread="+chatID)
	if err == nil || !strings.Contains(err.Error(), "your login is for") || len(*paths) != 0 {
		t.Fatalf("err = %v, requests = %v; want a host mismatch before any request", err, *paths)
	}
}

func TestParseDashboardChatShapes(t *testing.T) {
	for raw, ok := range map[string]bool{
		"/projects/p/chat?thread=" + chatID:                       true,
		"/projects/p/learning/chat?thread=" + chatID:              true,
		"/projects/p/mailboxes/m/chat?thread=" + chatID:           true,
		"/projects/p/tenants/t/mailboxes/m/chat?thread=" + chatID: true,
		"/projects/p/tenants/chat?thread=" + chatID:               false,
		"/runs/" + chatID: false,
	} {
		u, err := url.Parse("https://app.replypen.com" + raw)
		if err != nil {
			t.Fatal(err)
		}
		if got, is, err := parseDashboardChat(u); is != ok || (ok && (err != nil || got.session != chatID || got.project != "p")) {
			t.Errorf("%s: %+v %v %v, want ok=%v", raw, got, is, err, ok)
		}
	}
}
