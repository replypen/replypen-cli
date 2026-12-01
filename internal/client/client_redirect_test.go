package client

import (
	"net/http"
	"net/url"
	"testing"
)

func TestSameHostRedirectsRequiresSameOrigin(t *testing.T) {
	via := []*http.Request{{URL: &url.URL{Scheme: "https", Host: "app.replypen.com"}}}
	for _, tc := range []struct {
		to string
		ok bool
	}{
		{"https://app.replypen.com/api/v1/x", true},
		{"http://app.replypen.com/api/v1/x", false},
		{"https://evil.example/api/v1/x", false},
	} {
		u, _ := url.Parse(tc.to)
		if err := sameHostRedirects(&http.Request{URL: u}, via); (err == nil) != tc.ok {
			t.Fatalf("%s: err=%v, want ok=%v", tc.to, err, tc.ok)
		}
	}
}
