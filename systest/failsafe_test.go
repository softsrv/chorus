//go:build systest

package systest

import (
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSystem_FailsSafely tests that the running app handles failure modes safely:
//  1. Unreachable database: reports /health 200 {status:ok} and /ready 503 {status:unavailable}.
//  2. Bad configuration: exits non-zero within bounded deadline, logs "configuration error",
//     and never accepts connections on its port while it is alive.
//  3. Graceful shutdown: in-flight request finishes, exits 0, and logs "shutdown complete".
func TestSystem_FailsSafely(t *testing.T) {
	t.Run("unreachable database", func(t *testing.T) {
		// Pick an unused port by listening on loopback and immediately closing it.
		closedPort := freePort(t)
		badDBURL := "postgres://chorus:chorus@127.0.0.1:" + closedPort + "/chorus_test?sslmode=disable"

		// Start app overriding DATABASE_URL to unreachable host/port.
		// waitHealthy polls /health which answers 200 ok even without DB.
		app := startApp(t, appOpts{
			Env: map[string]string{
				"DATABASE_URL": badDBURL,
			},
		})

		var health struct {
			Status string `json:"status"`
		}
		app.do("GET", "/health", "", nil).expect(t, "GET /health with unreachable db", http.StatusOK).decode(t, &health)
		if health.Status != "ok" {
			t.Fatalf("GET /health status = %q, want ok", health.Status)
		}

		var ready struct {
			Status string `json:"status"`
		}
		app.do("GET", "/ready", "", nil).expect(t, "GET /ready with unreachable db", http.StatusServiceUnavailable).decode(t, &ready)
		if ready.Status != "unavailable" {
			t.Fatalf("GET /ready status = %q, want unavailable", ready.Status)
		}
	})

	t.Run("bad configuration", func(t *testing.T) {
		tests := []struct {
			name string
			env  map[string]string
		}{
			{
				name: "missing DATABASE_URL",
				env:  map[string]string{"DATABASE_URL": ""},
			},
			{
				name: "short JWT_SECRET 31 bytes",
				env:  map[string]string{"JWT_SECRET": "1234567890123456789012345678901"},
			},
			{
				name: "missing SMTP_HOST",
				env:  map[string]string{"SMTP_HOST": ""},
			},
			{
				name: "missing SMTP_PORT",
				env:  map[string]string{"SMTP_PORT": ""},
			},
			{
				name: "missing SMTP_FROM_EMAIL",
				env:  map[string]string{"SMTP_FROM_EMAIL": ""},
			},
			{
				name: "missing APP_BASE_URL",
				env:  map[string]string{"APP_BASE_URL": ""},
			},
			{
				name: "invalid GOOGLE_TOKEN_KEY",
				env:  map[string]string{"GOOGLE_TOKEN_KEY": "not-valid-base64-or-length"},
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				app := startApp(t, appOpts{
					Env:    tc.env,
					NoWait: true,
				})

				// While the process is alive, keep dialling its port: a dial
				// that connects means the app served before refusing its
				// configuration. Dialling after exit would prove nothing.
				addr := strings.TrimPrefix(app.BaseURL, "http://")
				deadline := time.After(5 * time.Second)
				dials := 0
			poll:
				for {
					select {
					case <-app.done:
						break poll
					case <-deadline:
						t.Fatalf("app did not exit within 5s; output:\n%s", app.Output())
					default:
					}
					conn, dialErr := net.DialTimeout("tcp", addr, 50*time.Millisecond)
					dials++
					if dialErr == nil {
						conn.Close()
						t.Fatalf("app accepted a connection on %s before exiting on bad configuration; output:\n%s", addr, app.Output())
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Logf("dialled %s %d times while the process was alive; none connected", addr, dials)

				code, err := app.Wait(time.Second)
				if err != nil {
					t.Fatalf("app did not exit within timeout: %v", err)
				}
				if code == 0 {
					t.Fatalf("expected non-zero exit code, got 0")
				}

				out := app.Output()
				if !strings.Contains(out, "configuration error") {
					t.Fatalf("expected output to contain %q, got:\n%s", "configuration error", out)
				}
			})
		}
	})

	t.Run("SIGTERM drain in-flight request", func(t *testing.T) {
		app := startApp(t, appOpts{})

		// Start a delayed-body POST request to keep a request demonstrably in flight.
		// /api/v1/auth/register parses JSON body with decodeJSON.
		// By feeding body chunks with a delay, the handler is actively reading when SIGTERM arrives.
		pipeR, pipeW := io.Pipe()

		type delayedResult struct {
			resp response
			err  error
		}
		respCh := make(chan delayedResult, 1)

		go func() {
			req, err := http.NewRequest("POST", app.BaseURL+"/api/v1/auth/register", pipeR)
			if err != nil {
				respCh <- delayedResult{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			// Use an HTTP client with longer timeout than the drain delay
			resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
			if err != nil {
				respCh <- delayedResult{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				respCh <- delayedResult{err: err}
				return
			}
			respCh <- delayedResult{resp: response{Status: resp.StatusCode, Header: resp.Header, Body: b}}
		}()

		// Send initial JSON chunk
		email := uniqueEmail(t)
		bodyPrefix := `{"email":"` + email + `","password":"` + fakePassword + `",`
		if _, err := pipeW.Write([]byte(bodyPrefix)); err != nil {
			t.Fatalf("write prefix to pipe: %v", err)
		}

		// Wait briefly so server starts reading the request
		time.Sleep(100 * time.Millisecond)

		// Send SIGTERM to the app process
		if err := app.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM: %v", err)
		}

		// Sleep briefly while request is still in flight under shutdown
		time.Sleep(200 * time.Millisecond)

		// Finish sending the body
		bodySuffix := `"display_name":"Systest User"}`
		if _, err := pipeW.Write([]byte(bodySuffix)); err != nil {
			t.Fatalf("write suffix to pipe: %v", err)
		}
		_ = pipeW.Close()

		// Wait for response with timeout
		var res delayedResult
		select {
		case res = <-respCh:
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for in-flight request to finish")
		}

		if res.err != nil {
			t.Fatalf("in-flight request failed: %v", res.err)
		}
		res.resp.expect(t, "in-flight register request", http.StatusAccepted)

		// Wait for process to exit
		code, err := app.Wait(35 * time.Second)
		if err != nil {
			t.Fatalf("process did not exit after SIGTERM: %v", err)
		}
		if code != 0 {
			t.Fatalf("process exited with code %d, want 0", code)
		}

		out := app.Output()
		if !strings.Contains(out, "shutdown complete") {
			t.Fatalf("expected output to contain %q, got:\n%s", "shutdown complete", out)
		}
	})

	t.Run("SIGTERM bounds auth email drain", testSIGTERMBoundsAuthDrain)
}

func testSIGTERMBoundsAuthDrain(t *testing.T) {
	// Accept the TCP connection but never send the SMTP greeting. Keep the
	// peer open until after the process exits so the test cannot unblock it.
	smtp, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen for stalled SMTP send: %v", err)
	}
	t.Cleanup(func() {
		if err := smtp.Close(); err != nil {
			t.Errorf("close stalled SMTP listener: %v", err)
		}
	})
	_, port, err := net.SplitHostPort(smtp.Addr().String())
	if err != nil {
		t.Fatalf("split SMTP address: %v", err)
	}
	app := startApp(t, appOpts{Env: map[string]string{"SMTP_PORT": port}})

	// net/http sends 100 Continue only when the handler first reads the
	// body. Hold the body until then so SIGTERM cannot beat the handler.
	body, writer := io.Pipe()
	defer writer.Close()
	continued := make(chan struct{})
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		Got100Continue: func() { close(continued) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.BaseURL+"/api/v1/auth/register", body)
	if err != nil {
		t.Fatalf("build held registration request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Expect", "100-continue")
	transport := &http.Transport{ExpectContinueTimeout: 15 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	type result struct {
		status int
		err    error
	}
	registration := make(chan result, 1)
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			registration <- result{err: err}
			return
		}
		defer resp.Body.Close()
		_, err = io.Copy(io.Discard, resp.Body)
		registration <- result{status: resp.StatusCode, err: err}
	}()

	select {
	case <-continued:
	case res := <-registration:
		t.Fatalf("registration returned before reading the held body: status %d, error %v", res.status, res.err)
	case <-time.After(3 * time.Second):
		t.Fatal("registration handler did not start reading the held body")
	}
	signaled := time.Now()
	if err := app.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal SIGTERM: %v", err)
	}
	for deadline := time.Now().Add(3 * time.Second); !strings.Contains(app.Output(), "shutdown signal received"); {
		if time.Now().After(deadline) {
			t.Fatalf("app did not start shutting down; output:\n%s", app.Output())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Start the SMTP send measurably after the shared 30s budget starts.
	time.Sleep(2 * time.Second)
	payload := `{"email":"` + uniqueEmail(t) + `","password":"` + fakePassword + `","display_name":"Systest User"}`
	bodyReleased := time.Now()
	if _, err := io.WriteString(writer, payload); err != nil {
		t.Fatalf("release registration body: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("finish registration body: %v", err)
	}
	res := <-registration // bounded by the HTTP client timeout
	if res.err != nil || res.status != http.StatusAccepted {
		t.Fatalf("in-flight registration: status %d, error %v; want 202; output:\n%s", res.status, res.err, app.Output())
	}

	if err := smtp.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set SMTP accept deadline: %v", err)
	}
	conn, err := smtp.Accept()
	if err != nil {
		t.Fatalf("no SMTP connection from registration: %v; output:\n%s", err, app.Output())
	}
	defer conn.Close()

	// A fresh 30s drain (or waiting for SMTP's own 30s timeout) cannot
	// finish before this bound: neither could start before body release.
	const budget = 30 * time.Second
	code, err := app.Wait(time.Until(bodyReleased.Add(budget)))
	if err != nil || code != 0 {
		t.Fatalf("shutdown after SIGTERM: exit %d, error %v; output:\n%s", code, err, app.Output())
	}
	if elapsed := time.Since(signaled); elapsed < budget {
		t.Errorf("app exited after %s, before the shared %s budget expired", elapsed, budget)
	}
	out := app.Output()
	if !strings.Contains(out, `level=ERROR msg="auth email drain" error="context deadline exceeded"`) ||
		!strings.Contains(out, "shutdown complete") ||
		strings.Contains(out, `msg="graceful shutdown"`) ||
		strings.Contains(out, `msg="send verification email"`) {
		t.Fatalf("want only the auth drain to time out, then shutdown complete; output:\n%s", out)
	}
}
