package oauth

import (
	"bufio"
	"fmt"
	"io"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// procNetMaxBytes bounds how much of one socket table is scanned, so a
// lookup cannot hold the callback up on a machine with a huge table. A
// connection listed past this point reads as owner unknown.
const procNetMaxBytes = 8 << 20

// procNetTCPFiles are the kernel's socket tables. A connection to
// 127.0.0.1 made from an IPv6 socket is listed in the second one.
var procNetTCPFiles = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// Indirections so tests can stand in for the operating system.
var (
	loopbackSelfUID = os.Geteuid
	loopbackPeerUID = procPeerUID
)

var loopbackV4 = [4]byte{127, 0, 0, 1}

// procPeerUID reports which user owns the local connection from remoteAddr
// to the listener on 127.0.0.1:listenPort. ok is false whenever that cannot
// be read: off Linux, when the table is missing or unreadable, or when no
// row for the connection is found within the scan limit.
func procPeerUID(remoteAddr string, listenPort int) (uid uint32, ok bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	return lookupPeerUID(remoteAddr, listenPort)
}

func lookupPeerUID(remoteAddr string, listenPort int) (uint32, bool) {
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil || peer.Port() == 0 || !peer.Addr().Unmap().Is4() {
		return 0, false
	}
	for _, name := range procNetTCPFiles {
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		uid, ok := findSocketUID(io.LimitReader(f, procNetMaxBytes), peer.Addr().Unmap().As4(), int(peer.Port()), listenPort)
		_ = f.Close()
		if ok {
			return uid, true
		}
	}
	return 0, false
}

// findSocketUID scans a /proc/net/tcp or /proc/net/tcp6 table for the
// caller's end of the connection: local side at peerIP:peerPort, remote
// side at 127.0.0.1:listenPort. The owner is the eighth column; the ninth
// must be present, which shows the read limit did not cut the owner short.
func findSocketUID(table io.Reader, peerIP [4]byte, peerPort, listenPort int) (uint32, bool) {
	rows := bufio.NewScanner(table)
	for rows.Scan() {
		fields := strings.Fields(rows.Text())
		if len(fields) < 9 || !isEndpoint(fields[1], peerIP, peerPort) || !isEndpoint(fields[2], loopbackV4, listenPort) {
			continue
		}
		uid, err := strconv.ParseUint(fields[7], 10, 32)
		if err != nil {
			return 0, false
		}
		return uint32(uid), true
	}
	return 0, false
}

// isEndpoint matches one "ADDRESS:PORT" hex column against an IPv4 address
// and port. The kernel prints the address in the machine's byte order, so
// both orders are accepted; the IPv6 table prints the same eight digits
// last for an IPv4-mapped address.
func isEndpoint(field string, ip [4]byte, port int) bool {
	i := strings.LastIndexByte(field, ':')
	if i < 0 {
		return false
	}
	got, err := strconv.ParseUint(field[i+1:], 16, 16)
	if err != nil || int(got) != port {
		return false
	}
	addr := strings.ToUpper(field[:i])
	return strings.HasSuffix(addr, fmt.Sprintf("%02X%02X%02X%02X", ip[3], ip[2], ip[1], ip[0])) ||
		strings.HasSuffix(addr, fmt.Sprintf("%02X%02X%02X%02X", ip[0], ip[1], ip[2], ip[3]))
}
