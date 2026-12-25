package server

import (
	"errors"
	"net"
	"net/netip"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Limits protecting the server from one address, or from everybody at once. In
// four months of production, one address never held more than 17 connections nor
// used more than 6 keys in ten minutes, companies behind one address included.
const (
	maxConnections           = 4000
	maxConnectionsPerAddress = 200

	// Memory held by large messages being received, or waiting for clients which
	// read slowly. Messages below the free size are never refused.
	messageMemoryFree       = 64 << 10
	messageMemoryTotal      = 256 << 20
	messageMemoryPerAddress = 80 << 20
	queueMemoryFree         = 1 << 20
	queueMemoryTotal        = 256 << 20

	// Target of the garbage collector, unless GOMEMLIMIT says otherwise. It is
	// not a hard limit: the collector only works harder when getting close.
	memoryTarget = 640 << 20

	// Keys an address may try without finding anybody, before it has to wait.
	keyGuessMax    = 30
	keyGuessWindow = 10 * time.Minute
)

// addressKey groups what belongs to one subscriber: an IPv4 address, or an IPv6
// /64 network, inside which anybody can change address at will. It is empty for
// addresses which are not public, such as those of a proxy in front of the
// server or of a local network: they stand for many users, and are not limited.
func addressKey(ip string) string {
	if !isPublicIP(ip) {
		return ""
	}
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	address = address.Unmap()
	if address.Is4() {
		return address.String()
	}
	prefix, err := address.Prefix(64)
	if err != nil {
		return ""
	}
	return prefix.String()
}

// quota counts what each address uses, within a total.
type quota struct {
	mu         sync.Mutex
	total      int
	byAddress  map[string]int
	maxTotal   int
	maxAddress int
}

func newQuota(maxTotal, maxAddress int) *quota {
	return &quota{byAddress: make(map[string]int), maxTotal: maxTotal, maxAddress: maxAddress}
}

func (q *quota) reserve(address string, n int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.total+n > q.maxTotal || (address != "" && q.byAddress[address]+n > q.maxAddress) {
		return false
	}
	q.total += n
	if address != "" {
		q.byAddress[address] += n
	}
	return true
}

func (q *quota) release(address string, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.total -= n
	if address == "" {
		return
	}
	if q.byAddress[address] -= n; q.byAddress[address] <= 0 {
		delete(q.byAddress, address)
	}
}

var (
	openConnections = newQuota(maxConnections, maxConnectionsPerAddress)
	messageMemory   = newQuota(messageMemoryTotal, messageMemoryPerAddress)
	queueMemory     atomic.Int64
)

var errMessageMemory = errors.New("too much memory is already used by large messages")

// messageBudget accounts for one message while it is received and handled.
type messageBudget struct {
	address string
	size    int
	held    int
}

// grow records that the message became larger.
func (b *messageBudget) grow(n int) error {
	b.size += n
	need := b.size - messageMemoryFree - b.held
	if need <= 0 {
		return nil
	}
	if !messageMemory.reserve(b.address, need) {
		return errMessageMemory
	}
	b.held += need
	return nil
}

func (b *messageBudget) release() {
	if b.held > 0 {
		messageMemory.release(b.address, b.held)
	}
	b.size, b.held = 0, 0
}

// countedConn gives its place back when it is closed.
type countedConn struct {
	*net.TCPConn
	once    sync.Once
	address string
}

func (c *countedConn) Close() error {
	err := c.TCPConn.Close()
	c.once.Do(func() { openConnections.release(c.address, 1) })
	return err
}

// keyGuesses slows down whoever looks for the keys in use by trying them one
// after the other. Joining a channel where nobody is waiting counts as a guess,
// once per key: a computer waiting for its technician, or reconnecting, always
// uses the same few. Past the limit, every key the address has not used yet is
// refused, whether somebody is there or not, so that nothing can be learned.
type keyGuesses struct {
	mu        sync.Mutex
	addresses map[string]*keyGuess
}

type keyGuess struct {
	until time.Time
	keys  map[string]struct{} // Tried without finding anybody.
	known map[string]struct{} // Shared with somebody, kept for later windows.
}

const (
	keyGuessMaxTracked = 10000
	keyGuessMaxKnown   = 500
)

var joinGuesses = &keyGuesses{addresses: make(map[string]*keyGuess)}

// allow tells whether an address may join a channel. The channel is occupied
// when somebody is already there.
func (g *keyGuesses) allow(address, channel string, occupied bool, now time.Time) bool {
	if address == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry := g.addresses[address]
	if entry == nil {
		if len(g.addresses) >= keyGuessMaxTracked {
			g.forget(now)
		}
		entry = &keyGuess{known: make(map[string]struct{})}
		g.addresses[address] = entry
	}
	if now.After(entry.until) {
		entry.until = now.Add(keyGuessWindow)
		entry.keys = make(map[string]struct{})
	}
	if _, known := entry.known[channel]; known {
		return true
	}
	if _, tried := entry.keys[channel]; tried {
		return true
	}
	if len(entry.keys) >= keyGuessMax {
		return false
	}
	if !occupied {
		entry.keys[channel] = struct{}{}
	} else if len(entry.known) < keyGuessMaxKnown {
		entry.known[channel] = struct{}{}
	}
	return true
}

// forget drops the addresses whose window is over, or all of them when none is.
// The caller must hold the lock.
func (g *keyGuesses) forget(now time.Time) {
	for address, entry := range g.addresses {
		if now.After(entry.until) {
			delete(g.addresses, address)
		}
	}
	if len(g.addresses) >= keyGuessMaxTracked {
		clear(g.addresses)
	}
}

// contain must be deferred by every goroutine serving a client. A bug met while
// handling one client then ends that client only, instead of the whole process.
func contain(what string) {
	if reason := recover(); reason != nil {
		logPanic(what, reason)
	}
}

// containConn does the same before a client exists, and closes the connection.
func containConn(conn net.Conn) {
	if reason := recover(); reason != nil {
		conn.Close()
		logPanic("a new connection", reason)
	}
}

func logPanic(what string, reason any) {
	text := "unknown reason"
	switch r := reason.(type) {
	case error:
		text = r.Error()
	case string:
		text = r
	}
	Log_error("Unexpected error in " + what + ", the server goes on: " + text + "\n" + string(debug.Stack()))
}

// clientLabel names a client in the log.
func clientLabel(c *Client) string {
	return "client " + strconv.Itoa(c.GetID())
}
