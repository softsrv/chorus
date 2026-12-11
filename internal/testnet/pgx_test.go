package testnet_test

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/softsrv/chorus/internal/testnet"
)

// ping builds a testnet pool for dsn and pings it, returning the ping error.
func ping(t *testing.T, dsn string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := testnet.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("NewPool(%q): %v", dsn, err)
	}
	defer pool.Close()
	return pool.Ping(ctx)
}

func TestPoolRefusesNonLoopbackHost(t *testing.T) {
	cases := []struct{ name, dsn, host string }{
		{"ip literal", "postgres://u:p@192.0.2.1:5432/db", "192.0.2.1"},
		{"dns name", "postgres://u:p@db.example.invalid/db", "db.example.invalid"},
		{"fallback host", "postgres://u:p@localhost:1,192.0.2.1:5432/db", "192.0.2.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			err := ping(t, tc.dsn)
			if !errors.Is(err, testnet.ErrExternalDial) {
				t.Fatalf("want ErrExternalDial, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.host) || !strings.Contains(err.Error(), "only loopback dials permitted") {
				t.Errorf("error should name %q and the reason, got %v", tc.host, err)
			}
			if time.Since(start) > 3*time.Second {
				t.Errorf("refusal took %v, want immediate", time.Since(start))
			}
		})
	}
}

// listen accepts connections on 127.0.0.1 and reports each accept on the returned channel,
// closing the connection at once (no Postgres: the ping fails, but only after dialing).
func listen(t *testing.T) (port int, accepted <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Logf("close listener: %v", err)
		}
	})
	ch := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			ch <- struct{}{}
			if err := c.Close(); err != nil {
				t.Logf("close conn: %v", err)
			}
		}
	}()
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", ln.Addr())
	}
	return tcp.Port, ch
}

func TestPoolDialsLoopbackHosts(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			port, accepted := listen(t)
			err := ping(t, "postgres://u:p@"+host+":"+strconv.Itoa(port)+"/db?sslmode=disable")
			if errors.Is(err, testnet.ErrExternalDial) {
				t.Fatalf("loopback host %s refused: %v", host, err)
			}
			select {
			case <-accepted:
			case <-time.After(3 * time.Second):
				t.Fatalf("listener never saw a connection from host %s (ping error: %v)", host, err)
			}
		})
	}
}

// A unix-socket DSN is permitted: it leaves no machine, so the dial runs and fails on
// the missing socket, not with ErrExternalDial.
func TestPoolPermitsUnixSocketDSN(t *testing.T) {
	err := ping(t, "host="+t.TempDir()+" user=u dbname=db")
	if err == nil {
		t.Fatal("ping with no server listening should fail")
	}
	if errors.Is(err, testnet.ErrExternalDial) {
		t.Fatalf("unix socket DSN must not be refused as external: %v", err)
	}
}

func TestPoolConfigRejectsBadDSN(t *testing.T) {
	if _, err := testnet.PoolConfig("postgres://u:p@host:notaport/db"); err == nil {
		t.Fatal("want parse error")
	}
}
