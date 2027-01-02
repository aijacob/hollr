package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIPIgnoresSpoofedForwardedFor(t *testing.T) {
	cases := []struct {
		name, remote, xff, want string
	}{
		{"direct client ignores headers", "198.51.100.7:4000", "1.2.3.4", "198.51.100.7"},
		{"proxy appends the real address", "127.0.0.1:5000", "1.2.3.4, 198.51.100.7", "198.51.100.7"},
		{"two internal proxies", "10.0.0.2:5000", "6.6.6.6, 198.51.100.7, 10.0.0.9", "198.51.100.7"},
		{"garbage before the real hop", "127.0.0.1:5000", "not-an-ip, 198.51.100.7", "198.51.100.7"},
		{"office client behind proxy", "127.0.0.1:5000", "192.168.1.20", "192.168.1.20"},
		{"no header behind proxy", "127.0.0.1:5000", "", "127.0.0.1"},
	}
	proxies, err := ParseTrustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{TrustedProxies: proxies}}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := s.findClient(r).ip; got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestContentDispositionKeepsNonASCIINames(t *testing.T) {
	if got := contentDisposition("attachment", "invoice.pdf"); got != `attachment; filename="invoice.pdf"` {
		t.Fatalf("ascii: %s", got)
	}
	got := contentDisposition("inline", `فاتورة "يناير".pdf`)
	if !strings.Contains(got, "filename*=UTF-8''") || strings.Count(got, `"`) != 2 {
		t.Fatalf("non-ascii: %s", got)
	}
	if strings.ContainsAny(contentDisposition("attachment", "a\r\nSet-Cookie: x"), "\r\n") {
		t.Fatal("header injection through filename")
	}
}
