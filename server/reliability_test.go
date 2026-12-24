package server

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// fakeConn is a connection without a network. When stalled, its writes last
// until their deadline, like those to a computer which no longer reads.
type fakeConn struct {
	in    chan []byte
	done  chan struct{}
	once  sync.Once
	mu    sync.Mutex
	stall bool
	until time.Time
	sent  []string
}

func newFakeConn() *fakeConn {
	return &fakeConn{in: make(chan []byte), done: make(chan struct{})}
}

func (f *fakeConn) ReadMessage() ([]byte, error) {
	select {
	case b := <-f.in:
		return b, nil
	case <-f.done:
		return nil, io.EOF
	}
}

func (f *fakeConn) WriteMessage(b []byte) error {
	f.mu.Lock()
	stall, until := f.stall, f.until
	if !stall {
		f.sent = append(f.sent, string(b))
	}
	f.mu.Unlock()
	if !stall {
		return nil
	}
	select {
	case <-time.After(time.Until(until)):
		return errors.New("write deadline exceeded")
	case <-f.done:
		return net.ErrClosed
	}
}

func (f *fakeConn) SetWriteDeadline(until time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.until = until
	return nil
}

func (f *fakeConn) received(text string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, message := range f.sent {
		if strings.Contains(message, text) {
			count++
		}
	}
	return count
}

func (f *fakeConn) SetReadLimit(int)     {}
func (f *fakeConn) Close() error         { f.once.Do(func() { close(f.done) }); return nil }
func (f *fakeConn) RemoteAddr() net.Addr { return httpRemoteAddr("192.0.2.9:1234") }

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for: " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

// runClient runs a client until the end of the test, and waits for it so that
// it does not overlap the next one.
func runClient(t *testing.T, c *Client) {
	t.Helper()
	ended := make(chan struct{})
	go func() { defer close(ended); c.listen() }()
	t.Cleanup(func() { c.Close(); <-ended })
}

func fakeClient(t *testing.T, s *Server) (*Client, *fakeConn) {
	t.Helper()
	conn := newFakeConn()
	c := s.newHTTPClient(conn, conn.RemoteAddr())
	runClient(t, c)
	return c, conn
}

func joinMessage(channel, role string) []byte {
	return []byte(fmt.Sprintf(`{"type":"join","channel":%q,"connection_type":%q}`, channel, role))
}

func fakeMember(t *testing.T, s *Server, channel, role string) (*Client, *fakeConn) {
	t.Helper()
	c, conn := fakeClient(t, s)
	conn.in <- joinMessage(channel, role)
	eventually(t, "the join", func() bool { return c.GetChannel() != nil })
	return c, conn
}

// Go stops the whole process when a map changes while it is walked, so this test
// does not fail when the protection is missing: it takes everything down.
func TestMembersComeAndGoWhileAnotherSpeaks(t *testing.T) {
	s := New("test")
	_, speaker := fakeMember(t, s, "crowd", connTypeSlave)
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(stop) {
				c := s.newHTTPClient(newFakeConn(), httpRemoteAddr("192.0.2.9:1"))
				wg.Add(1)
				go func() { defer wg.Done(); c.listen() }()
				c.SetConnectionType(connTypeMaster)
				JoinChannel("crowd", "", false, c)
				c.Close()
			}
		}()
	}
	for time.Now().Before(stop) {
		speaker.in <- []byte(`{"type":"speak"}`)
	}
	wg.Wait()
}

func TestClientsArrivingTogetherShareTheChannel(t *testing.T) {
	s := New("test")
	for i := range 3000 {
		name := fmt.Sprintf("together-%d", i)
		// A first member leaves while two others arrive.
		first := s.newHTTPClient(newFakeConn(), httpRemoteAddr("192.0.2.9:1"))
		first.SetConnectionType(connTypeSlave)
		JoinChannel(name, "", false, first)
		pair := make([]*Client, 2)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); RemoveClient(first) }()
		for j := range pair {
			pair[j] = s.newHTTPClient(newFakeConn(), httpRemoteAddr("192.0.2.9:1"))
			pair[j].SetConnectionType(connTypeSlave)
			wg.Add(1)
			go func() { defer wg.Done(); JoinChannel(name, "", false, pair[j]) }()
		}
		wg.Wait()
		if pair[0].GetChannel() != pair[1].GetChannel() || FindChannel(name) != pair[0].GetChannel() {
			t.Fatalf("round %d: two members of one channel cannot see each other", i)
		}
		for _, c := range pair {
			RemoveClient(c)
		}
		if FindChannel(name) != nil {
			t.Fatalf("round %d: the empty channel was not removed", i)
		}
		for _, c := range append(pair, first) {
			c.Close()
			s.Done()
		}
	}
}

func TestStalledClientDoesNotHoldTheOthers(t *testing.T) {
	s := New("test")
	_, speaker := fakeMember(t, s, "stalled", connTypeSlave)
	_, good := fakeMember(t, s, "stalled", connTypeMaster)
	bad, badConn := fakeMember(t, s, "stalled", connTypeMaster)
	badConn.mu.Lock()
	badConn.stall = true
	badConn.mu.Unlock()
	start := time.Now()
	const count = outQueueMaxMessages + 500
	for i := range count {
		speaker.in <- []byte(`{"type":"speak"}`)
		if i%1000 == 999 { // Let the healthy client keep up.
			eventually(t, "the healthy client", func() bool { return good.received("speak") == i+1 })
		}
	}
	eventually(t, "every message", func() bool { return good.received("speak") == count })
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("the healthy members waited for the stalled one: %v", elapsed)
	}
	eventually(t, "the stalled client to be removed", func() bool { return !FindClient(bad) })
}

func TestUnknownRoleCannotControlALockedChannel(t *testing.T) {
	s := New("test")
	_, target := fakeMember(t, s, "lock_vault__password__secret", connTypeSlave)
	for _, test := range []struct {
		channel, role string
		allowed       bool
	}{
		{"vault", connTypeMaster, false},
		{"vault", "other", false},
		{"vault", "", false},
		{"vault__password__secret", connTypeMaster, true},
	} {
		_, conn := fakeMember(t, s, test.channel, test.role)
		before := target.received(`"key"`)
		conn.in <- []byte(`{"type":"key","vk_code":65}`)
		conn.in <- []byte(``) // Read only once the key has been handled.
		time.Sleep(20 * time.Millisecond)
		if got := target.received(`"key"`) > before; got != test.allowed {
			t.Errorf("role %q on %q: key delivered = %v, want %v", test.role, test.channel, got, test.allowed)
		}
	}
}

func TestClientWhichNeverJoinsIsClosed(t *testing.T) {
	s := New("test")
	s.joinTimeout = 100 * time.Millisecond
	idle, _ := fakeClient(t, s)
	member, _ := fakeMember(t, s, "patient", connTypeSlave)
	eventually(t, "the idle client to be removed", func() bool { return !FindClient(idle) })
	time.Sleep(200 * time.Millisecond)
	if !FindClient(member) {
		t.Fatal("a client which joined was closed too")
	}
}

func TestSilentTLSConnectionNeverBecomesAClient(t *testing.T) {
	previous := protocolDetectTimeout
	protocolDetectTimeout = 200 * time.Millisecond
	defer func() { protocolDetectTimeout = previous }()
	config, err := gen_cert()
	if err != nil {
		t.Fatal(err)
	}
	s := NewWithTLSConfig("127.0.0.1:0", config)
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	defer func() { s.Stop(); s.Wait() }()
	conn, err := net.Dial("tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	list, _ := snapshotClients()
	for _, c := range list {
		if c.s == s {
			t.Fatal("a silent connection was registered as a client")
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the silent connection was left open: %v", err)
	}
}

func TestRawConnEnforcesTheReadLimit(t *testing.T) {
	long := strings.Repeat("x", 10000)
	conn := newRawConnWithReader(nil, bufio.NewReader(strings.NewReader(long+"\n"+long+"\n")), '\n')
	conn.SetReadLimit(20000)
	if message, err := conn.ReadMessage(); err != nil || string(message) != long {
		t.Fatalf("a message longer than the buffer was altered: %d bytes, %v", len(message), err)
	}
	conn.SetReadLimit(5000)
	if _, err := conn.ReadMessage(); !errors.Is(err, errMessageTooLarge) {
		t.Fatalf("expected the limit to apply, got %v", err)
	}
}

type failingListener struct {
	net.Listener
	failures int
}

func (l *failingListener) Accept() (net.Conn, error) {
	if l.failures > 0 {
		l.failures--
		return nil, errors.New("too many open files")
	}
	return l.Listener.Accept()
}

func TestListenerSurvivesPassingErrors(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &tunedListener{Listener: &failingListener{Listener: inner, failures: 5}}
	client, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("a passing error closed the listener: %v", err)
	}
	conn.Close()
	inner.Close()
	if _, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected a closed listener to be reported, got %v", err)
	}
}

func TestInvalidJSONDoesNotBlockHTTPSSessions(t *testing.T) {
	session := newHTTPSession("id", [32]byte{}, httpRemoteAddr("192.0.2.1:1"), nil)
	c := &Client{conn: newHTTPConn(session)}
	for _, message := range []string{`{"hz":NaN}`, `[1]`, `not json`, `{"type":"speak"}`} {
		if err := c.write([]byte(message)); err != nil {
			t.Fatalf("%s closed the session: %v", message, err)
		}
	}
	messages, _, _ := session.messagesAfter(0, 0)
	if len(messages) != 1 || messages[0].sequence != 1 || string(messages[0].payload) != `{"type":"speak"}` {
		t.Fatalf("unexpected backlog: %v", messages)
	}
}

func TestHTTPSBodyLimitGrowsAfterJoining(t *testing.T) {
	s := New("test")
	session, _, err := newHTTPRelayManager(defaultHTTPRelayConfig()).create(httpRemoteAddr("192.0.2.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	c := s.newHTTPClient(newHTTPConn(session), session.remoteAddr)
	runClient(t, c)
	eventually(t, "the initial limit", func() bool { return session.bodyLimit() == maxMessageBeforeJoin })
	if err := session.acceptInbound(1, joinMessage("body-limit", connTypeSlave)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the limit of a member", func() bool { return session.bodyLimit() == 32<<20+4096 })
}

// A page reading the history must not delay the relay, and events have to reach
// the database complete and in order.
func TestHistoryIsWrittenInTheBackground(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	store, err := openAdminHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	adminHistoryState.Lock()
	previous := adminHistoryState.store
	adminHistoryState.store = store
	adminHistoryState.Unlock()
	defer func() {
		adminHistoryState.Lock()
		adminHistoryState.store = previous
		adminHistoryState.Unlock()
	}()
	release := make(chan struct{})
	store.enqueue(func() { <-release }) // A disk which does not answer.
	s := New("test")
	c := s.newHTTPClient(newFakeConn(), httpRemoteAddr("192.0.2.9:1"))
	start := time.Now()
	recordHistoryConnection(c)
	c.SetConnectionType(connTypeSlave)
	JoinChannel("history", "", false, c)
	finishHistoryConnection(c)
	RemoveClient(c)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the relay waited for the history: %v", elapsed)
	}
	close(release)
	store.flush()
	connections, err := store.loadConnections(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(connections) != 1 || connections[0].Channel != "history" || connections[0].Type != connTypeSlave || !connections[0].EndedKnown {
		t.Fatalf("unexpected history: %+v", connections)
	}
	store.purge(time.Now().Add(adminHistoryRetention + time.Hour))
	if connections, _ = store.loadConnections(nil, nil); len(connections) != 0 {
		t.Fatal("the old connection was not purged")
	}
	stopAdminHistory()
}

func TestDamagedPasswordFileIsNotAFirstRun(t *testing.T) {
	resetAdmissionState(t)
	previous := adminPasswordFile
	defer func() { adminPasswordFile = previous }()
	adminPasswordFile = filepath.Join(t.TempDir(), "admin.hash")
	if err := loadAdminPassword(); err != nil || adminPasswordDefined() {
		t.Fatalf("a missing file must be a first run: %v", err)
	}
	for _, content := range []string{"", "\n", "$2a$10$truncated"} {
		if err := os.WriteFile(adminPasswordFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := loadAdminPassword(); err == nil {
			t.Errorf("the content %q was accepted", content)
		}
	}
	if err := setAdminPassword("correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if err := setAdminPassword("another password"); !errors.Is(err, errAdminPasswordDefined) {
		t.Fatalf("the password was defined twice: %v", err)
	}
	stored, _ := os.ReadFile(adminPasswordFile)
	if bcrypt.CompareHashAndPassword([]byte(strings.TrimSpace(string(stored))), []byte("correct horse battery")) != nil {
		t.Fatal("the stored hash does not match")
	}
	if err := loadAdminPassword(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(adminPasswordFile)); len(entries) != 1 {
		t.Fatalf("a temporary file was left behind: %v", entries)
	}
}

func TestLoginAttemptsAreLimited(t *testing.T) {
	resetAdmissionState(t)
	previous := adminLogins
	adminLogins = newLoginLimiter()
	defer func() { adminLogins = previous }()
	hash, _ := bcrypt.GenerateFromPassword([]byte("right password"), bcrypt.MinCost)
	adminPasswordHash = hash
	login := func(ip, password string) int {
		body := strings.NewReader("username=" + AdminUsername + "&password=" + password)
		r := httptest.NewRequest(http.MethodPost, "/admin/login", body)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = ip + ":1234"
		w := httptest.NewRecorder()
		handleAdminLogin(w, r)
		return w.Code
	}
	for i := range loginMaxFailures {
		if code := login("192.0.2.1", "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d", i+1, code)
		}
	}
	if code := login("192.0.2.1", "right+password"); code != http.StatusTooManyRequests {
		t.Fatalf("the limit was not applied: status %d", code)
	}
	if code := login("192.0.2.2", "right+password"); code != http.StatusSeeOther {
		t.Fatalf("another address was refused: status %d", code)
	}
	if _, allowed := adminLogins.reserve("192.0.2.1", time.Now().Add(loginWindow+time.Minute)); !allowed {
		t.Fatal("the address stays refused after the delay")
	}
}

// The dashboard receives values chosen by strangers, such as channel names.
func TestDashboardNeverBuildsHTMLFromValues(t *testing.T) {
	for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(adminDashboardHTML, forbidden) {
			t.Errorf("the dashboard uses %s", forbidden)
		}
	}
}

func TestPartialStartIsRefused(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	previousServers, previousStop := Servers, StopServers
	defer func() { Servers, StopServers = previousServers, previousStop }()
	stopped := false
	StopServers = func() { stopped = true }
	first := New("127.0.0.1:0")
	Servers = []*Server{first, New(busy.Addr().String())}
	if count := Start(); count != 0 || !stopped {
		t.Fatalf("the server started with %d addresses out of 2, stopped=%v", count, stopped)
	}
	first.Stop()
	first.Wait()
}

func TestFileExistsToleratesEveryError(t *testing.T) {
	if fileExists("invalid\x00name") {
		t.Fatal("an unreadable path was reported as existing")
	}
}

func TestJoinedMessageIsStillValidJSON(t *testing.T) {
	s := New("test")
	_, speaker := fakeMember(t, s, "origin", connTypeSlave)
	_, listener := fakeMember(t, s, "origin", connTypeMaster)
	speaker.in <- []byte(`{"type":"speak","sequence":["é"]}`)
	eventually(t, "the message", func() bool { return listener.received("speak") == 1 })
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if !json.Valid([]byte(listener.sent[len(listener.sent)-1])) {
		t.Fatal("the relayed message is not valid JSON")
	}
}
