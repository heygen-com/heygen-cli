package oauth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestStartLoopbackServer_HappyPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	if lb.Port == 0 {
		t.Error("Port should be assigned")
	}
	if !strings.HasPrefix(lb.RedirectURI, "http://127.0.0.1:") {
		t.Errorf("RedirectURI = %q", lb.RedirectURI)
	}

	cbURL := lb.RedirectURI + "?" + url.Values{
		"code":  {"the-code"},
		"state": {"the-state"},
	}.Encode()
	resp, err := http.Get(cbURL) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Signed in") {
		t.Errorf("expected success page, got %s", body)
	}

	select {
	case r := <-results:
		if r.Err != nil {
			t.Fatalf("unexpected Err: %v", r.Err)
		}
		if r.Code != "the-code" {
			t.Errorf("Code = %q", r.Code)
		}
		if r.State != "the-state" {
			t.Errorf("State = %q", r.State)
		}
		if r.RedirectURI != lb.RedirectURI {
			t.Errorf("RedirectURI = %q, want %q", r.RedirectURI, lb.RedirectURI)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

// A request that fails the state check proves nothing about who sent it, so it gets its 400 page and ends nothing:
// any local process can reach this port, and letting one bad GET end the login hands it the login's outcome.
func TestStartLoopbackServer_WrongStateLeavesLoginWaiting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "expected-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	for _, bad := range []url.Values{
		{"code": {"forged-code"}},
		{"code": {"forged-code"}, "state": {"different-state"}},
		{"error": {"access_denied"}, "state": {"attacker-state"}},
		{"error": {"access_denied"}},
	} {
		resp, err := http.Get(lb.RedirectURI + "?" + bad.Encode()) //nolint:noctx // test client
		if err != nil {
			t.Fatalf("GET %v: %v", bad, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_state") {
			t.Errorf("GET %v: status = %d, body=%s; want 400 invalid_state", bad, resp.StatusCode, body)
		}
	}

	resp, err := http.Get(lb.RedirectURI + "?" + url.Values{"code": {"the-code"}, "state": {"expected-state"}}.Encode()) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET real callback: %v", err)
	}
	_ = resp.Body.Close()

	select {
	case r := <-results:
		if r.Err != nil || r.Code != "the-code" {
			t.Fatalf("result = %+v, want the real callback's code", r)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

func TestStartLoopbackServer_PropagatesIdPError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	cbURL := lb.RedirectURI + "?" + url.Values{
		"error":             {"access_denied"},
		"error_description": {"user said no"},
		"state":             {"the-state"},
	}.Encode()
	resp, err := http.Get(cbURL) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	_ = resp.Body.Close()

	select {
	case r := <-results:
		if r.Err == nil {
			t.Fatal("expected error result")
		}
		if !strings.Contains(r.Err.Error(), "access_denied") {
			t.Errorf("err = %v, want to include error code", r.Err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

func TestStartLoopbackServer_MissingCodeRejects(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	cbURL := lb.RedirectURI + "?state=the-state"
	resp, err := http.Get(cbURL) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}

	select {
	case r := <-results:
		if r.Err == nil {
			t.Fatal("expected error result")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

func TestStartLoopbackServer_ContextCancelDelivers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	cancel()

	select {
	case r := <-results:
		if r.Err == nil {
			t.Fatal("expected error result on cancel")
		}
		if !errors.Is(r.Err, context.Canceled) {
			t.Errorf("want context.Canceled in chain, got %v", r.Err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancel result")
	}
}

func TestStartLoopbackServer_RejectsNonGet(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lb, _, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	resp, err := http.Post(lb.RedirectURI, "text/plain", strings.NewReader("nope")) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("POST callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", resp.StatusCode)
	}
}

func TestStartLoopbackServer_ValidatesArgs(t *testing.T) {
	tests := []struct {
		name, path, state string
		wantSentinel      bool
	}{
		{"empty path", "", "s", true},
		{"path missing slash", "callback", "s", true},
		{"path with question mark", "/cb?source=cli", "s", true},
		{"path with fragment", "/cb#frag", "s", true},
		{"empty state", "/cb", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := StartLoopbackServer(context.Background(), tc.path, tc.state)
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.wantSentinel && !errors.Is(err, ErrInvalidRedirectPath) {
				t.Errorf("expected ErrInvalidRedirectPath, got %v", err)
			}
			if !tc.wantSentinel && errors.Is(err, ErrInvalidRedirectPath) {
				t.Errorf("did not expect ErrInvalidRedirectPath, got %v", err)
			}
		})
	}
}

// Every callback-reachable error result must wrap a sentinel: the CLI
// maps them to distinct analytics reasons with errors.Is, so an
// unwrapped error silently collapses back into the catch-all bucket.
// Non-callback deliveries live elsewhere: the timer in
// TestStartLoopbackServer_TimerDeliversTimeoutSentinel, cancellation in
// TestStartLoopbackServer_ContextCancelDelivers.
func TestStartLoopbackServer_ErrorsWrapSentinels(t *testing.T) {
	tests := []struct {
		name  string
		query url.Values
		want  error
	}{
		{
			name:  "user declined",
			query: url.Values{"error": {"access_denied"}, "error_description": {"user said no"}, "state": {"the-state"}},
			want:  ErrAuthorizeDenied,
		},
		{
			name:  "other IdP error",
			query: url.Values{"error": {"invalid_scope"}, "state": {"the-state"}},
			want:  ErrAuthorizeFailed,
		},
		{
			name:  "missing code",
			query: url.Values{"state": {"the-state"}},
			want:  ErrMissingCode,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
			if err != nil {
				t.Fatalf("StartLoopbackServer: %v", err)
			}
			defer stop()

			resp, err := http.Get(lb.RedirectURI + "?" + tt.query.Encode()) //nolint:noctx // test client
			if err != nil {
				t.Fatalf("GET callback: %v", err)
			}
			_ = resp.Body.Close()

			select {
			case r := <-results:
				if !errors.Is(r.Err, tt.want) {
					t.Errorf("err = %v, want wrapping %v", r.Err, tt.want)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for result")
			}
		})
	}
}

// access_denied must not fall into ErrAuthorizeFailed: the two are split
// so telemetry can separate a user declining (expected) from an IdP
// misconfiguration (our bug).
func TestStartLoopbackServer_DeniedIsNotGenericAuthorizeFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	resp, err := http.Get(lb.RedirectURI + "?error=access_denied&state=the-state") //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	_ = resp.Body.Close()

	select {
	case r := <-results:
		if !errors.Is(r.Err, ErrAuthorizeDenied) {
			t.Fatalf("err = %v, want ErrAuthorizeDenied", r.Err)
		}
		if errors.Is(r.Err, ErrAuthorizeFailed) {
			t.Errorf("access_denied must not match ErrAuthorizeFailed, got %v", r.Err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

// The timer path is what produced ~68% of production login failures, so
// it gets a real test via the unexported timeout seam rather than a
// five-minute wait. Covers the seam's timer branch, not the exported
// wrapper's choice of duration.
func TestStartLoopbackServer_TimerDeliversTimeoutSentinel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, results, stop, err := startLoopbackServer(ctx, "/oauth/callback", "the-state", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("startLoopbackServer: %v", err)
	}
	defer stop()

	select {
	case r := <-results:
		if !errors.Is(r.Err, ErrLoopbackTimeout) {
			t.Errorf("err = %v, want ErrLoopbackTimeout", r.Err)
		}
		// Must NOT look like cancellation: the two map to different
		// analytics reasons and the caller distinguishes them.
		if errors.Is(r.Err, ErrLoopbackCanceled) {
			t.Errorf("timer result must not match ErrLoopbackCanceled, got %v", r.Err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for timer result")
	}
}

// Pins the shipped timeout value only. It does NOT prove the exported
// wrapper still forwards it — the timer is not observable without
// waiting it out — so treat this as a guard against the constant
// drifting, not against the wiring changing.
func TestDefaultLoopbackTimeout_Unchanged(t *testing.T) {
	if DefaultLoopbackTimeout != 5*time.Minute {
		t.Errorf("DefaultLoopbackTimeout = %v, want 5m", DefaultLoopbackTimeout)
	}
}

// listenAddr is the host:port the server listens on.
func listenAddr(lb *LoopbackServer) string {
	addr := strings.TrimPrefix(lb.RedirectURI, "http://")
	return addr[:strings.IndexByte(addr, '/')]
}

// The listener serves a fixed number of connections at a time. While that many are open and silent, the next
// caller waits; it is served as soon as one of them closes.
func TestStartLoopbackServer_ServesFewConnectionsAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	held := make([]net.Conn, 0, maxLoopbackConns)
	defer func() {
		for _, conn := range held {
			_ = conn.Close()
		}
	}()
	for i := 0; i < maxLoopbackConns; i++ {
		conn, err := net.Dial("tcp", listenAddr(lb)) //nolint:noctx // test client
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		held = append(held, conn)
	}

	served := make(chan int, 1)
	go func() {
		q := url.Values{"code": {"the-code"}, "state": {"the-state"}}
		resp, err := http.Get(lb.RedirectURI + "?" + q.Encode()) //nolint:noctx // test client
		if err != nil {
			served <- 0
			return
		}
		_ = resp.Body.Close()
		served <- resp.StatusCode
	}()

	select {
	case status := <-served:
		t.Fatalf("callback answered with %d while %d connections were open", status, maxLoopbackConns)
	case <-time.After(300 * time.Millisecond):
	}

	_ = held[0].Close()
	select {
	case status := <-served:
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("callback still waiting after a connection closed")
	}
	select {
	case r := <-results:
		if r.Err != nil || r.Code != "the-code" {
			t.Errorf("result = %+v, want the code", r)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

// Every reply ends its connection, also one the callback handler did not write.
func TestStartLoopbackServer_ClosesConnectionAfterReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lb, _, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	conn, err := net.Dial("tcp", listenAddr(lb)) //nolint:noctx // test client
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /elsewhere HTTP/1.1\r\nHost: "+listenAddr(lb)+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	reply, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("connection still open after the reply: %v", err)
	}
	if !strings.HasPrefix(string(reply), "HTTP/1.1 404") {
		t.Errorf("reply = %q, want a 404", reply)
	}
}
