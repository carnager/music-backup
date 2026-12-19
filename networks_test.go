package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRestrictNetworks(t *testing.T) {
	c := Config{AllowedNetworks: "192.168.1.0/24, 127.0.0.1/32, 2001:db8::/64"}
	prefixes, err := c.allowedPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		peer string
		want int
	}{
		{"192.168.1.8:1234", 204}, {"192.168.2.8:1234", 403},
		{"[::ffff:192.168.1.8]:1234", 204}, {"127.0.0.1:87", 204}, {"127.0.0.2:87", 403},
		{"[2001:db8::1]:90", 204}, {"[2001:db8:0:1::1]:90", 403}, {"invalid", 403},
	} {
		r := httptest.NewRequest("POST", "/api/restore", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		w := httptest.NewRecorder()
		restrictNetworks(prefixes, next).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s got %d, want %d", tc.peer, w.Code, tc.want)
		}
	}
	w := httptest.NewRecorder()
	restrictNetworks(nil, next).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 204 {
		t.Errorf("unset allowlist returned %d", w.Code)
	}
}

func TestListenerDiagnostic(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ networks, level string }{
		{"", "WARN"}, {"0.0.0.0/0", "WARN"}, {"::/0", "WARN"}, {"10.0.0.0/8", "OK"},
		{"127.0.0.1/32,", "FAIL"}, {"10.0.0.0/8,bad", "FAIL"}, {" ", "FAIL"},
	} {
		c := Config{Listen: "0.0.0.0:8098", AllowedNetworks: tc.networks, Checksums: dir + "/list", RestoreDir: dir + "/restore"}
		checks, _ := c.doctor(t.Context())
		var got string
		for _, d := range checks {
			if d.Name == "listener" {
				got = d.Level
			}
		}
		if got != tc.level {
			t.Errorf("%q got %q, want %q", tc.networks, got, tc.level)
		}
	}
}
