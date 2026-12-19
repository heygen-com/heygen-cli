package oauth

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// procNetMaxBytes bounds how much of one socket table is scanned, so a
// lookup cannot hold the callback up on a machine with a huge table. A
// connection listed past this point reads as not open.
const procNetMaxBytes = 8 << 20

// procNetTCPFiles are the kernel's socket tables. A connection to
// 127.0.0.1 made from an IPv6 socket is listed in the second one.
var procNetTCPFiles = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// Indirections so tests can stand in for the operating system.
var (
	loopbackSelfUID = os.Geteuid
	loopbackPeerUID = procPeerUID
	openSocketTable = os.Open
)

var loopbackV4 = [4]byte{127, 0, 0, 1}

// peerStatus says how much the socket table told about the caller's
// connection.
type peerStatus int

const (
	// peerUnreadable: there is no socket table to read here.
	peerUnreadable peerStatus = iota
	// peerNotOpen: the tables are there and do not show the caller's
	// connection as open.
	peerNotOpen
	// peerOpen: the caller's connection is open and its owner was read.
	peerOpen
)

// procPeerUID reports which user owns the local connection from remoteAddr
// to the listener on 127.0.0.1:listenPort. The uid is meaningful only with
// peerOpen. Off Linux the answer is always peerUnreadable.
func procPeerUID(remoteAddr string, listenPort int) (uint32, peerStatus) {
	if runtime.GOOS != "linux" {
		return 0, peerUnreadable
	}
	return lookupPeerUID(remoteAddr, listenPort)
}

// lookupPeerUID answers peerUnreadable only when every table is missing or
// closed to this user, which is how a machine without the tables looks.
// Anything else short of an open row for the caller is peerNotOpen: no
// row, a row past the scan limit, a remote address that cannot belong to
// this listener, or a table that is there but could not be opened this
// time (no descriptor or memory to spare, an interrupted call).
func lookupPeerUID(remoteAddr string, listenPort int) (uint32, peerStatus) {
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil || peer.Port() == 0 || !peer.Addr().Unmap().Is4() {
		return 0, peerNotOpen
	}
	status := peerUnreadable
	for _, name := range procNetTCPFiles {
		f, err := openSocketTable(name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
				status = peerNotOpen
			}
			continue
		}
		status = peerNotOpen
		uid, ok := findSocketUID(io.LimitReader(f, procNetMaxBytes), peer.Addr().Unmap().As4(), int(peer.Port()), listenPort)
		_ = f.Close()
		if ok {
			return uid, peerOpen
		}
	}
	return 0, status
}

// procTCPEstablished is the state column of a connection that is open in
// both directions.
const procTCPEstablished = 1

// findSocketUID scans a /proc/net/tcp or /proc/net/tcp6 table for the
// caller's end of the connection: local side at peerIP:peerPort, remote
// side at 127.0.0.1:listenPort. Only a row for an open connection that a
// process still holds counts: state established (fourth column) and an
// inode (tenth column) that is not 0. The kernel also lists a connection
// its caller has closed, with owner 0 and inode 0, and such a row names
// nobody. The owner is the eighth column; the eleventh must be present,
// which shows the read limit did not cut the inode short.
func findSocketUID(table io.Reader, peerIP [4]byte, peerPort, listenPort int) (uint32, bool) {
	rows := bufio.NewScanner(table)
	for rows.Scan() {
		fields := strings.Fields(rows.Text())
		if len(fields) < 11 || !isEndpoint(fields[1], peerIP, peerPort) || !isEndpoint(fields[2], loopbackV4, listenPort) {
			continue
		}
		state, err := strconv.ParseUint(fields[3], 16, 8)
		if err != nil || state != procTCPEstablished {
			continue
		}
		inode, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil || inode == 0 {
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
