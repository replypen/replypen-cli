package cli

import "testing"

func TestLocalServerOnlyThisMachine(t *testing.T) {
	for base, want := range map[string]bool{
		"http://localhost:22390": true, "http://127.0.0.1:8080": true,
		"https://app.replypen.com": false, "https://app.replypen.com:443": false, "https://staging.replypen.com": false,
	} {
		if got := localServer(base); got != want {
			t.Errorf("localServer(%q) = %v, want %v", base, got, want)
		}
	}
}

func TestDecidedStateFromResponse(t *testing.T) {
	if got := decidedState([]byte(`{"status":"rejected"}`)); got != "rejected" {
		t.Fatalf("got %q", got)
	}
	if got := decidedState([]byte(`{}`)); got != "decided" {
		t.Fatalf("got %q", got)
	}
}
