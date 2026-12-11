package testnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ErrExternalDial is returned by every testnet seam (CheckLoopback, DialContext,
// the RefuseExternal transport and the PoolConfig/ConfigurePgx dial and lookup)
// when it is asked to reach a non-loopback host; it does not depend on RefuseExternal being active.
var ErrExternalDial = errors.New("testnet: external network dial refused")

// RefuseExternal replaces http.DefaultTransport with a clone whose DialContext returns
// an error naming the host for any non-loopback address, before any network traffic,
// and still dials loopback addresses normally.
// It returns a restore func that reinstates the original transport.
func RefuseExternal() func() {
	orig := http.DefaultTransport

	var clone *http.Transport
	if t, ok := orig.(*http.Transport); ok {
		clone = t.Clone()
	} else {
		clone = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}

	origDialContext := clone.DialContext
	if origDialContext == nil {
		origDialContext = plainDialer().DialContext
	}

	clone.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialLoopback(ctx, network, addr, origDialContext)
	}

	if clone.DialTLSContext != nil {
		origDialTLSContext := clone.DialTLSContext
		clone.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialLoopback(ctx, network, addr, origDialTLSContext)
		}
	}

	http.DefaultTransport = clone

	return func() {
		http.DefaultTransport = orig
	}
}

// CheckLoopback returns an error wrapping ErrExternalDial and naming the host when addr
// (a bare host or host:port, IPv4, IPv6 or DNS name) is not loopback. It never resolves
// names: the decision is made on the host string alone, before any network traffic.
func CheckLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")

	if !isLoopback(host) {
		return fmt.Errorf("%w to %s (only loopback dials permitted)", ErrExternalDial, host)
	}
	return nil
}

// DialContext is the shared refusing dial: it dials addr with a plain net.Dialer only
// when CheckLoopback allows it, and otherwise returns the ErrExternalDial error. Its
// signature fits smtp mailers and any other dial seam.
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return dialLoopback(ctx, network, addr, plainDialer().DialContext)
}

func dialLoopback(ctx context.Context, network, addr string, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	if err := CheckLoopback(addr); err != nil {
		return nil, err
	}
	return dial(ctx, network, addr)
}

func plainDialer() *net.Dialer {
	return &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
}

// isLoopback reports whether host is a loopback IP or loopback hostname.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}
