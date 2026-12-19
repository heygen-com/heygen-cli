package oauth

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// stubCallerCheck replaces the two lookups the callback uses to compare the caller's user with its own, for one test.
func stubCallerCheck(t *testing.T, self int, peer func(remoteAddr string, listenPort int) (uint32, peerStatus)) {
	t.Helper()
	oldSelf, oldPeer := loopbackSelfUID, loopbackPeerUID
	loopbackSelfUID = func() int { return self }
	loopbackPeerUID = peer
	t.Cleanup(func() { loopbackSelfUID, loopbackPeerUID = oldSelf, oldPeer })
}

func getCallback(t *testing.T, lb *LoopbackServer, code string) (int, string) {
	t.Helper()
	q := url.Values{"code": {code}, "state": {lb.ExpectedState}}
	resp, err := http.Get(lb.RedirectURI + "?" + q.Encode()) //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(body)
}

// A callback from a connection another user owns gets a 403 page and ends nothing, even with the right state:
// the login keeps waiting, and the browser's own callback still completes it.
func TestStartLoopbackServer_OtherUserCallerLeavesLoginWaiting(t *testing.T) {
	var peer atomic.Uint32
	peer.Store(2002)
	var askedPort atomic.Int64
	stubCallerCheck(t, 1001, func(_ string, listenPort int) (uint32, peerStatus) {
		askedPort.Store(int64(listenPort))
		return peer.Load(), peerOpen
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	// A wrong state is answered by the state check alone, before any lookup.
	resp, err := http.Get(lb.RedirectURI + "?code=x&state=wrong") //nolint:noctx // test client
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || askedPort.Load() != 0 {
		t.Errorf("wrong state: status = %d, lookup asked = %v; want 400 and no lookup", resp.StatusCode, askedPort.Load() != 0)
	}

	status, body := getCallback(t, lb, "other-users-code")
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403 (body=%s)", status, body)
	}
	if !strings.Contains(body, "still waiting") {
		t.Errorf("page should say the sign-in is still waiting, got %s", body)
	}
	if got := askedPort.Load(); got != int64(lb.Port) {
		t.Errorf("lookup was asked about port %d, want the listener port %d", got, lb.Port)
	}
	select {
	case r := <-results:
		t.Fatalf("refused callback must not deliver a result, got %+v", r)
	case <-time.After(100 * time.Millisecond):
	}

	peer.Store(1001)
	if status, body := getCallback(t, lb, "own-code"); status != http.StatusOK {
		t.Fatalf("own callback after a refused one: status = %d, body=%s", status, body)
	}
	select {
	case r := <-results:
		if r.Err != nil || r.Code != "own-code" {
			t.Errorf("result = %+v, want Code own-code", r)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

// With a socket table to read, the callback counts only while the table shows the caller's connection open. A
// caller whose connection is closed, closing or not listed gets a 403 page and ends nothing, whatever it sends
// and however often, and the browser's own callback still completes the login afterwards.
func TestStartLoopbackServer_CallerNotShownOpenLeavesLoginWaiting(t *testing.T) {
	var status atomic.Int64
	status.Store(int64(peerNotOpen))
	var uid atomic.Uint32
	stubCallerCheck(t, 1001, func(string, int) (uint32, peerStatus) {
		return uid.Load(), peerStatus(status.Load())
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
	if err != nil {
		t.Fatalf("StartLoopbackServer: %v", err)
	}
	defer stop()

	// The number that comes with "not open" means nothing: the user's own id and 0 are refused like any other.
	for _, n := range []uint32{1001, 0, 2002, 1001, 0} {
		uid.Store(n)
		if status, body := getCallback(t, lb, "a-code"); status != http.StatusForbidden || !strings.Contains(body, "still waiting") {
			t.Errorf("uid %d: status = %d, want 403 with the still-waiting page (body=%s)", n, status, body)
		}
		resp, err := http.Get(lb.RedirectURI + "?error=access_denied&state=the-state") //nolint:noctx // test client
		if err != nil {
			t.Fatalf("GET callback: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("uid %d: error callback status = %d, want 403", n, resp.StatusCode)
		}
	}
	select {
	case r := <-results:
		t.Fatalf("refused callbacks must not deliver a result, got %+v", r)
	case <-time.After(100 * time.Millisecond):
	}

	uid.Store(1001)
	status.Store(int64(peerOpen))
	if status, body := getCallback(t, lb, "own-code"); status != http.StatusOK {
		t.Fatalf("own callback after refused ones: status = %d, body=%s", status, body)
	}
	select {
	case r := <-results:
		if r.Err != nil || r.Code != "own-code" {
			t.Errorf("result = %+v, want Code own-code", r)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for result")
	}
}

// The check accepts an open connection owned by the same user or by root, and everything on a machine with no
// socket table to read, as before.
func TestStartLoopbackServer_CallerCheckAccepts(t *testing.T) {
	cases := []struct {
		name    string
		self    int
		peer    uint32
		status  peerStatus
		wantAsk bool
	}{
		{"same user", 1001, 1001, peerOpen, true},
		{"no socket table to read", 1001, 0, peerUnreadable, true},
		{"no socket table ignores the returned number", 1001, 2002, peerUnreadable, true},
		{"open connection owned by root, such as a localhost relay", 1001, 0, peerOpen, true},
		{"CLI running as root skips the check", 0, 2002, peerOpen, false},
		{"platform without user ids skips the check", -1, 2002, peerOpen, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Bool
			stubCallerCheck(t, tc.self, func(string, int) (uint32, peerStatus) {
				asked.Store(true)
				return tc.peer, tc.status
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lb, results, stop, err := StartLoopbackServer(ctx, "/oauth/callback", "the-state")
			if err != nil {
				t.Fatalf("StartLoopbackServer: %v", err)
			}
			defer stop()

			if status, body := getCallback(t, lb, "the-code"); status != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", status, body)
			}
			select {
			case r := <-results:
				if r.Err != nil || r.Code != "the-code" {
					t.Errorf("result = %+v, want Code the-code", r)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for result")
			}
			if asked.Load() != tc.wantAsk {
				t.Errorf("owner lookup called = %v, want %v", asked.Load(), tc.wantAsk)
			}
		})
	}
}

const procTCPHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func procTCPRow(local, remote, uid string) string {
	return procTCPRowIn(local, remote, "01", uid, "4242")
}

// procTCPRowIn is a row in the given connection state (01 is an open connection) with the given inode column.
func procTCPRowIn(local, remote, state, uid, inode string) string {
	return "   0: " + local + " " + remote + " " + state + " 00000000:00000000 00:00000000 00000000  " + uid + "        0 " + inode + " 1 0000000000000000 20 4 30 10 -1\n"
}

func TestFindSocketUID(t *testing.T) {
	// Caller 127.0.0.1:40000 (9C40) unless stated, listener port 8080 (1F90).
	row := procTCPRow
	lo, lo2 := [4]byte{127, 0, 0, 1}, [4]byte{127, 0, 0, 2}
	cases := []struct {
		name    string
		peer    [4]byte
		table   string
		wantUID uint32
		wantOK  bool
	}{
		{"little-endian loopback row", lo, procTCPHeader + row("0100007F:9C40", "0100007F:1F90", "1000"), 1000, true},
		{"big-endian loopback row", lo, procTCPHeader + row("7F000001:9C40", "7F000001:1F90", "1000"), 1000, true},
		{"IPv4-mapped row from the IPv6 table", lo, procTCPHeader + row("0000000000000000FFFF00000100007F:9C40", "0000000000000000FFFF00000100007F:1F90", "1000"), 1000, true},
		{"lowercase hex", lo, procTCPHeader + row("0100007f:9c40", "0100007f:1f90", "1000"), 1000, true},
		{"root-owned row", lo, procTCPHeader + row("0100007F:9C40", "0100007F:1F90", "0"), 0, true},
		{"caller bound to another loopback address", lo2, procTCPHeader + row("0200007F:9C40", "0100007F:1F90", "2002"), 2002, true},
		{
			"same caller port from two addresses: each caller gets its own row",
			lo2,
			procTCPHeader + row("0100007F:9C40", "0100007F:1F90", "1000") + row("0200007F:9C40", "0100007F:1F90", "2002"),
			2002, true,
		},
		{
			"skips the listener's own side and other sockets",
			lo,
			procTCPHeader +
				row("0100007F:1F90", "00000000:0000", "7") +
				row("0100007F:1F90", "0100007F:9C40", "7") +
				row("0100007F:9C41", "0100007F:1F90", "8") +
				row("0100007F:9C40", "0100007F:1F91", "9") +
				row("0100007F:9C40", "0100007F:1F90", "1000"),
			1000, true,
		},
		{"same ports to a listener that is not this one", lo, procTCPHeader + row("0100007F:9C40", "5DB8D822:1F90", "1000"), 0, false},
		{"port that only shares a suffix", lo, procTCPHeader + row("0100007F:19C40", "0100007F:1F90", "1000"), 0, false},
		{"no matching row", lo, procTCPHeader + row("0100007F:9C41", "0100007F:1F90", "1000"), 0, false},
		{"header only", lo, procTCPHeader, 0, false},
		{"empty", lo, "", 0, false},
		{"row cut inside the uid column", lo, procTCPHeader + "   0: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  10", 0, false},
		{"uid that is not a number", lo, procTCPHeader + row("0100007F:9C40", "0100007F:1F90", "abc"), 0, false},
		{"uid too large for a user id", lo, procTCPHeader + row("0100007F:9C40", "0100007F:1F90", "4294967296"), 0, false},
		// Once a caller closes its end the kernel keeps the row for a while with owner 0 and inode 0.
		{"closed by the caller, first half", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "04", "0", "0"), 0, false},
		{"closed by the caller, second half", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "05", "0", "0"), 0, false},
		{"both ends closing", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "0B", "0", "0"), 0, false},
		{"last acknowledgement pending", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "09", "0", "0"), 0, false},
		{
			"short row of a connection that has ended", lo,
			procTCPHeader + "   0: 0100007F:9C40 0100007F:1F90 06 00000000:00000000 03:00000BB8 00000000     0        0 0 3 0000000000000000\n",
			0, false,
		},
		{"open state but no inode", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "01", "0", "0"), 0, false},
		{"open state, own user, but no inode", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "01", "1000", "0"), 0, false},
		{"half closed with its owner still listed", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "04", "1000", "4242"), 0, false},
		{"still connecting", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "02", "1000", "4242"), 0, false},
		{"state that is not a number", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "zz", "1000", "4242"), 0, false},
		{"inode that is not a number", lo, procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "01", "1000", "x"), 0, false},
		{"row cut inside the inode column", lo, procTCPHeader + "   0: 0100007F:9C40 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1000        0 42", 0, false},
		{
			"an ended row before the open one for the same caller",
			lo,
			procTCPHeader + procTCPRowIn("0100007F:9C40", "0100007F:1F90", "06", "0", "0") + row("0100007F:9C40", "0100007F:1F90", "1000"),
			1000, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uid, ok := findSocketUID(strings.NewReader(tc.table), tc.peer, 40000, 8080)
			if uid != tc.wantUID || ok != tc.wantOK {
				t.Errorf("findSocketUID = (%d, %v), want (%d, %v)", uid, ok, tc.wantUID, tc.wantOK)
			}
		})
	}
}

func TestLookupPeerUID_Tables(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir + "/" + name
	}
	match := procTCPRow("0100007F:9C40", "0100007F:1F90", "1000")
	other := procTCPRow("0100007F:9C41", "0100007F:1F90", "8")
	small := write("small", procTCPHeader+other+match)
	without := write("without", procTCPHeader+other)
	// The caller's row sits past the scan limit: a table that large never shows the connection as open.
	past := write("past", procTCPHeader+strings.Repeat(other, procNetMaxBytes/len(other)+1)+match)
	old := procNetTCPFiles
	t.Cleanup(func() { procNetTCPFiles = old })

	procNetTCPFiles = []string{past}
	if uid, status := lookupPeerUID("127.0.0.1:40000", 8080); status != peerNotOpen {
		t.Errorf("row past the scan limit: got (%d, %v), want not open", uid, status)
	}
	procNetTCPFiles = []string{dir + "/missing", dir + "/missing-too"}
	if uid, status := lookupPeerUID("127.0.0.1:40000", 8080); status != peerUnreadable {
		t.Errorf("no table: got (%d, %v), want unreadable", uid, status)
	}
	procNetTCPFiles = []string{dir + "/missing", without}
	if uid, status := lookupPeerUID("127.0.0.1:40000", 8080); status != peerNotOpen {
		t.Errorf("one table, caller not listed: got (%d, %v), want not open", uid, status)
	}
	procNetTCPFiles = []string{without, without}
	if uid, status := lookupPeerUID("127.0.0.1:40000", 8080); status != peerNotOpen {
		t.Errorf("caller not listed: got (%d, %v), want not open", uid, status)
	}
	procNetTCPFiles = []string{dir + "/missing", small}
	if uid, status := lookupPeerUID("127.0.0.1:40000", 8080); status != peerOpen || uid != 1000 {
		t.Errorf("second table: got (%d, %v), want (1000, open)", uid, status)
	}
	if uid, status := lookupPeerUID("[::ffff:127.0.0.1]:40000", 8080); status != peerOpen || uid != 1000 {
		t.Errorf("IPv4-mapped remote address: got (%d, %v), want (1000, open)", uid, status)
	}
	for _, addr := range []string{"", "127.0.0.1", "127.0.0.1:http", "127.0.0.1:0", "127.0.0.1:70000", "[::1]:40000"} {
		if uid, status := lookupPeerUID(addr, 8080); status != peerNotOpen {
			t.Errorf("remote address %q: got (%d, %v), want not open", addr, uid, status)
		}
	}
}

// Only a table that is missing, or that this user may not read, counts as no table. A table that is there but
// could not be opened this time reads as not open, unless another table shows the caller's row.
func TestLookupPeerUID_TableOpenErrors(t *testing.T) {
	dir := t.TempDir()
	listed := dir + "/listed"
	row := procTCPRow("0100007F:9C40", "0100007F:1F90", "1000")
	if err := os.WriteFile(listed, []byte(procTCPHeader+row), 0o600); err != nil {
		t.Fatal(err)
	}
	failures := map[string]error{
		"missing":  syscall.ENOENT,
		"denied":   syscall.EACCES,
		"refused":  syscall.EPERM,
		"no-files": syscall.EMFILE,
		"no-table": syscall.ENFILE,
		"no-room":  syscall.ENOMEM,
		"stopped":  syscall.EINTR,
	}
	oldOpen, oldFiles := openSocketTable, procNetTCPFiles
	t.Cleanup(func() { openSocketTable, procNetTCPFiles = oldOpen, oldFiles })
	openSocketTable = func(name string) (*os.File, error) {
		if err, ok := failures[name]; ok {
			return nil, &os.PathError{Op: "open", Path: name, Err: err}
		}
		return os.Open(name)
	}

	cases := []struct {
		name  string
		files []string
		want  peerStatus
	}{
		{"both missing", []string{"missing", "missing"}, peerUnreadable},
		{"both denied", []string{"denied", "refused"}, peerUnreadable},
		{"missing and denied", []string{"missing", "denied"}, peerUnreadable},
		{"out of descriptors", []string{"no-files", "no-files"}, peerNotOpen},
		{"system table full", []string{"no-table", "no-table"}, peerNotOpen},
		{"out of memory", []string{"no-room", "no-room"}, peerNotOpen},
		{"interrupted", []string{"stopped", "stopped"}, peerNotOpen},
		{"failed then missing", []string{"no-files", "missing"}, peerNotOpen},
		{"denied then failed", []string{"denied", "no-files"}, peerNotOpen},
		{"failed then listed", []string{"no-files", listed}, peerOpen},
	}
	for _, tc := range cases {
		procNetTCPFiles = tc.files
		uid, status := lookupPeerUID("127.0.0.1:40000", 8080)
		if status != tc.want || (status == peerOpen && uid != 1000) {
			t.Errorf("%s: got (%d, %v), want %v", tc.name, uid, status, tc.want)
		}
	}
}

// On Linux the real table names this process as the owner of a connection it opened to its own listener,
// whichever local address the connection was bound to.
func TestProcPeerUID_OwnConnection(t *testing.T) {
	if runtime.GOOS != "linux" {
		if uid, status := procPeerUID("127.0.0.1:40000", 8080); status != peerUnreadable {
			t.Errorf("got (%d, %v) on %s, want unreadable", uid, status, runtime.GOOS)
		}
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port
	if _, status := procPeerUID("127.0.0.1:1", port); status == peerUnreadable {
		t.Skip("socket table is not readable here")
	} else if status != peerNotOpen {
		t.Fatal("a connection that does not exist reads as open")
	}
	for _, source := range []string{"127.0.0.1", "127.0.0.2"} {
		dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(source)}}
		conn, err := dialer.Dial("tcp", ln.Addr().String()) //nolint:noctx // test client
		if err != nil {
			t.Fatalf("dial from %s: %v", source, err)
		}
		addr := conn.LocalAddr().String()
		uid, status := procPeerUID(addr, port)
		if status != peerOpen || uid != uint32(os.Getuid()) {
			t.Errorf("from %s: got (%d, %v), want (%d, open)", source, uid, status, os.Getuid())
		}
		// Once the caller has closed its end, the same connection no longer reads as open, whatever the
		// kernel still lists for it.
		_ = conn.Close()
		for i := 0; i < 20; i++ {
			if uid, status := procPeerUID(addr, port); status != peerNotOpen {
				t.Fatalf("from %s after close: got (%d, %v), want not open", source, uid, status)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}
