package testnet

import (
	"context"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lookupLoopback is the pgconn.LookupFunc of test pools. It never resolves a name: it
// refuses a non-loopback host with ErrExternalDial before any DNS traffic, and hands a
// loopback host (127.0.0.1, ::1, localhost, *.localhost) back unchanged for the refusing
// dial to connect to.
func lookupLoopback(_ context.Context, host string) ([]string, error) {
	if err := CheckLoopback(host); err != nil {
		return nil, err
	}
	return []string{host}, nil
}

// dialPgx is the pgconn.DialFunc of test pools: the shared refusing dial for TCP, and a
// plain dial for a unix socket, which leaves the machine by no route.
func dialPgx(ctx context.Context, network, addr string) (net.Conn, error) {
	if network == "unix" {
		return plainDialer().DialContext(ctx, network, addr)
	}
	return DialContext(ctx, network, addr)
}

// PoolConfig parses dsn and points every dial of the pool at the refusing seam: a host
// that is not loopback fails to connect with an error wrapping ErrExternalDial, naming
// the host, before any traffic. There is no opt-out, so a remote test database is refused.
// A unix-socket DSN (host=/some/dir) is permitted: it reaches only this machine.
// A config copied from this one (ConnConfig.Copy()) keeps the refusing funcs.
func PoolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("testnet: parse database url: %w", err)
	}
	ConfigurePgx(&cfg.ConnConfig.Config)
	return cfg, nil
}

// ConfigurePgx sets the refusing DialFunc and LookupFunc on c. pgx uses them for the
// primary host and for every fallback host of a multi-host DSN.
func ConfigurePgx(c *pgconn.Config) {
	c.DialFunc = dialPgx
	c.LookupFunc = lookupLoopback
}

// NewPool is PoolConfig followed by pgxpool.NewWithConfig.
func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := PoolConfig(dsn)
	if err != nil {
		return nil, err
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}
