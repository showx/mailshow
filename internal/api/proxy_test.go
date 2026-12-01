package api

import (
	"net/http/httptest"
	"testing"
)

func TestClientIPTrustsOnlyConfiguredLoopbackProxy(t *testing.T) {
	for _, tc := range []struct {
		peer   string
		header string
		trust  bool
		want   string
	}{
		{"127.0.0.1:4200", "192.0.2.1", false, "127.0.0.1"},
		{"192.0.2.2:4200", "192.0.2.1", true, "192.0.2.2"},
		{"[::1]:4200", "192.0.2.1", true, "192.0.2.1"},
		{"127.0.0.1:4200", "invalid", true, "127.0.0.1"},
	} {
		r := httptest.NewRequest("POST", "/api/login", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Real-IP", tc.header)
		if got := clientIP(r, tc.trust); got != tc.want {
			t.Errorf("peer %s, header %s, trust %v: got %s, want %s", tc.peer, tc.header, tc.trust, got, tc.want)
		}
	}
}
