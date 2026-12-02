package middleware

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	tests := []struct {
		name    string
		xff     []string
		proxies int
		want    string
	}{
		{"no proxies ignores header", []string{"203.0.113.9"}, 0, "192.0.2.1"},
		{"one proxy, no header", nil, 1, "192.0.2.1"},
		{"one proxy, single entry", []string{"203.0.113.9"}, 1, "203.0.113.9"},
		{"one proxy ignores spoofed leftmost", []string{"1.2.3.4, 203.0.113.9"}, 1, "203.0.113.9"},
		{"one proxy ignores many spoofed", []string{"1.1.1.1,2.2.2.2 , 203.0.113.9"}, 1, "203.0.113.9"},
		{"two proxies (load balancer + Cloud Run)", []string{"1.2.3.4, 203.0.113.9, 198.51.100.7"}, 2, "203.0.113.9"},
		{"too few entries falls back", []string{"203.0.113.9"}, 2, "192.0.2.1"},
		{"empty chosen entry falls back", []string{"1.2.3.4, "}, 1, "192.0.2.1"},
		{"multiple header lines combine in order", []string{"1.2.3.4", "203.0.113.9"}, 1, "203.0.113.9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = "192.0.2.1:54321"
			for _, v := range tt.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := ClientIP(r, tt.proxies); got != tt.want {
				t.Errorf("ClientIP = %q, want %q", got, tt.want)
			}
		})
	}
}
