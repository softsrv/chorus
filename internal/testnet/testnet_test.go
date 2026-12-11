package testnet_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/testnet"
)

func TestRefuseExternal(t *testing.T) {
	origTransport := http.DefaultTransport

	restore := testnet.RefuseExternal()
	defer func() {
		restore()
		if http.DefaultTransport != origTransport {
			t.Errorf("cleanup: expected http.DefaultTransport to be restored to original")
		}
	}()

	if http.DefaultTransport == origTransport {
		t.Fatal("expected http.DefaultTransport to be replaced by a clone")
	}

	client := &http.Client{
		Timeout: 2 * time.Second,
	}

	// 1. Dials to non-loopback addresses must fail immediately with an error naming the host.
	testCases := []struct {
		url          string
		expectedHost string
	}{
		{url: "http://192.0.2.1:8080/test", expectedHost: "192.0.2.1"},
		{url: "http://example.com/api", expectedHost: "example.com"},
		{url: "http://10.0.0.1:9000", expectedHost: "10.0.0.1"},
	}

	for _, tc := range testCases {
		start := time.Now()
		resp, err := client.Get(tc.url)
		elapsed := time.Since(start)

		if err == nil {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close response from %s: %v", tc.url, err)
			}
			t.Fatalf("expected error dialing non-loopback URL %s, got response %d", tc.url, resp.StatusCode)
		}

		if elapsed > 500*time.Millisecond {
			t.Errorf("dial to %s took %v, expected immediate refusal", tc.url, elapsed)
		}

		if !strings.Contains(err.Error(), tc.expectedHost) {
			t.Errorf("expected error to contain host %q, got: %v", tc.expectedHost, err)
		}

		if !errors.Is(err, testnet.ErrExternalDial) {
			t.Errorf("expected error to wrap ErrExternalDial, got: %v", err)
		}
	}

	// 2. Loopback server requests must succeed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("ok")); err != nil {
			t.Errorf("write test response: %v", err)
		}
	}))
	defer srv.Close()

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("expected loopback request to succeed, got error: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close loopback response: %v", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK from loopback server, got %d", resp.StatusCode)
	}

	// 3. Restore reinstates the original transport.
	restore()
	if http.DefaultTransport != origTransport {
		t.Fatalf("expected http.DefaultTransport to be restored to original")
	}
}

func TestDialContextRefusesNonLoopback(t *testing.T) {
	for _, addr := range []string{
		"192.0.2.1:25", "192.0.2.1", "10.0.0.1:5432", "[2001:db8::1]:25", "2001:db8::1",
		"smtp.example.com:25", "smtp.example.com", "evil-localhost.example.com:25", "localhost.example.com:25",
	} {
		conn, err := testnet.DialContext(context.Background(), "tcp", addr)
		if err == nil {
			if cerr := conn.Close(); cerr != nil {
				t.Errorf("%s: close: %v", addr, cerr)
			}
			t.Fatalf("%s: expected refusal, got a connection", addr)
		}
		if !errors.Is(err, testnet.ErrExternalDial) {
			t.Errorf("%s: expected ErrExternalDial, got %v", addr, err)
		}
		host := strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]")
		if i := strings.LastIndex(host, "]:"); i >= 0 {
			host = host[:i]
		} else if strings.Count(host, ":") == 1 {
			host = host[:strings.Index(host, ":")]
		}
		if !strings.Contains(err.Error(), host) {
			t.Errorf("%s: expected error to name host %q, got %v", addr, host, err)
		}
		if cerr := testnet.CheckLoopback(addr); !errors.Is(cerr, testnet.ErrExternalDial) {
			t.Errorf("%s: CheckLoopback = %v", addr, cerr)
		}
	}
}

func TestDialContextDialsLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if err := c.Close(); err != nil {
				return
			}
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}

	for _, host := range []string{"127.0.0.1", "localhost", "foo.localhost"} {
		conn, err := testnet.DialContext(context.Background(), "tcp", net.JoinHostPort(host, port))
		if err != nil {
			t.Errorf("%s: expected loopback dial to succeed, got %v", host, err)
			continue
		}
		if err := conn.Close(); err != nil {
			t.Errorf("%s: close: %v", host, err)
		}
	}

}

// TestDialContextDialsIPv6Loopback drives the real DialContext path to a ::1
// listener: the IPv6 loopback outcome is a connection, not just a passed check.
func TestDialContextDialsIPv6Loopback(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("host cannot listen on IPv6 loopback [::1], so the ::1 dial cannot be driven here: %v", err)
	}
	accepted := make(chan struct{}, 1)
	defer func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	}()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		accepted <- struct{}{}
		if err := c.Close(); err != nil {
			return
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}

	conn, err := testnet.DialContext(context.Background(), "tcp", net.JoinHostPort("::1", port))
	if err != nil {
		t.Fatalf("[::1]:%s: expected loopback dial to succeed, got %v", port, err)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the ::1 listener never accepted the dial")
	}
}
