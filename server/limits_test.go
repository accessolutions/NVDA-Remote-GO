package server

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crypto/x509"

	"github.com/gorilla/websocket"
)

func TestAddOrigin(t *testing.T) {
	for _, test := range []struct{ message, want string }{
		{`{"type":"speak","n":12345678901234567890,"s":"<é>"}`, `{"type":"speak","n":12345678901234567890,"s":"<é>","origin":7}`},
		{` { } `, `{"origin":7}`},
		{`{"origin":3,"type":"key"}`, `{"origin":7,"type":"key"}`},
		{"{\"type\":\n\"key\"}", `{"origin":7,"type":"key"}`},
	} {
		got, err := addOrigin([]byte(test.message), 7)
		if err != nil || string(got) != test.want {
			t.Errorf("%s: got %s, %v", test.message, got, err)
		}
	}
	// A field name written with an escape must not hide another sender.
	got, err := addOrigin([]byte(`{"\u006frigin":3}`), 7)
	var decoded map[string]any
	if err != nil || json.Unmarshal(got, &decoded) != nil || decoded["origin"] != float64(7) {
		t.Errorf("the sender can be forged: %s, %v", got, err)
	}
	for _, message := range []string{`null`, `[1]`, `"x"`, `1`, `{"a":NaN}`, `{`, ``, `{"a":1}{"b":2}`} {
		if got, err := addOrigin([]byte(message), 7); err == nil || string(got) != message {
			t.Errorf("%q was accepted: %s", message, got)
		}
		if message != `` {
			_, _ = JsonAdd([]byte(message), "origin", 7)
		}
	}
}

func startRawServer(t *testing.T) *Server {
	t.Helper()
	config, err := gen_cert()
	if err != nil {
		t.Fatal(err)
	}
	s := NewWithTLSConfig("127.0.0.1:0", config)
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop(); s.Wait() })
	return s
}

func joinRaw(t *testing.T, addr, channel, role string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, reader := dialRaw(t, addr)
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.Write(append(joinMessage(channel, role), '\n')); err != nil {
		t.Fatal(err)
	}
	if got := readTypedMessage(t, reader); got != "channel_joined" {
		t.Fatalf("expected channel_joined, got %q", got)
	}
	return conn, reader
}

// "null" used to stop the whole server.
func TestStrangeMessagesDoNotStopTheServer(t *testing.T) {
	s := startRawServer(t)
	conn, reader := joinRaw(t, s.Addr(), "strange", connTypeSlave)
	for _, message := range []string{"null", "[]", "1", `"x"`, "{", `{"type":null}`, `{"type":"capabilities","capabilities":null}`} {
		if _, err := fmt.Fprintln(conn, message); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = joinRaw(t, s.Addr(), "strange", connTypeMaster)
	if got := readTypedMessage(t, reader); got != "client_joined" {
		t.Fatalf("the sender was disconnected, got %q", got)
	}
}

func TestPanicOnlyEndsItsClient(t *testing.T) {
	cmd_add("test_panic", func(*Client, *Data) { panic("on purpose") })
	defer delete(command, "test_panic")
	s := startRawServer(t)
	_, other := joinRaw(t, s.Addr(), "panic", connTypeSlave)
	conn, reader := dialRaw(t, s.Addr())
	defer conn.Close()
	if _, err := conn.Write([]byte(`{"type":"test_panic"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := reader.ReadByte(); err == nil || os.IsTimeout(err) {
		t.Fatalf("the faulty client was not disconnected: %v", err)
	}
	_, _ = joinRaw(t, s.Addr(), "panic", connTypeMaster)
	if got := readTypedMessage(t, other); got != "client_joined" {
		t.Fatalf("another client suffered from the panic: %q", got)
	}
}

func TestAddressKeys(t *testing.T) {
	for ip, want := range map[string]string{
		"203.0.113.5":        "203.0.113.5",
		"::ffff:203.0.113.5": "203.0.113.5",
		"2a01:e0a:1:2:3::4":  "2a01:e0a:1:2::/64",
		"127.0.0.1":          "",
		"192.168.1.2":        "",
		"":                   "",
	} {
		if got := addressKey(ip); got != want {
			t.Errorf("%q: got %q, want %q", ip, got, want)
		}
	}
}

func TestQuota(t *testing.T) {
	q := newQuota(10, 4)
	if !q.reserve("a", 4) || q.reserve("a", 1) || !q.reserve("b", 1) || !q.reserve("", 5) || q.reserve("c", 1) {
		t.Fatal("the limits are not applied")
	}
	q.release("a", 4)
	q.release("b", 1)
	q.release("", 5)
	if q.total != 0 || len(q.byAddress) != 0 {
		t.Fatalf("something is left: %d, %v", q.total, q.byAddress)
	}
}

func TestConnectionsAreCountedUntilClosed(t *testing.T) {
	openConnections.mu.Lock()
	before := openConnections.total
	openConnections.mu.Unlock()
	s := startRawServer(t)
	conn, _ := joinRaw(t, s.Addr(), "counted", connTypeSlave)
	count := func() int {
		openConnections.mu.Lock()
		defer openConnections.mu.Unlock()
		return openConnections.total
	}
	if got := count(); got <= before-1 {
		t.Fatalf("the connection is not counted: %d", got)
	}
	open := count()
	conn.Close()
	eventually(t, "the place to be given back", func() bool { return count() < open })
}

func TestMessageMemoryIsGivenBack(t *testing.T) {
	previous := messageMemory
	messageMemory = newQuota(1<<20, 1<<20)
	defer func() { messageMemory = previous }()
	big := strings.Repeat("x", 600<<10)
	conn := newRawConnWithReader(nil, bufio.NewReader(strings.NewReader(big+"\n"+big+"\n"+big+big+"\n")), '\n')
	for range 2 {
		if _, err := conn.ReadMessage(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ReadMessage(); err != errMessageMemory {
		t.Fatalf("expected the memory limit to apply, got %v", err)
	}
	conn.releaseMemory()
	if messageMemory.total != 0 {
		t.Fatalf("%d bytes are still counted", messageMemory.total)
	}
}

func TestQueueMemoryIsGivenBack(t *testing.T) {
	before := queueMemory.Load()
	q := newOutQueue()
	for range 10 {
		q.push(make([]byte, 1000))
	}
	if group := q.popGroup(3500); len(group) != 3 {
		t.Fatalf("got a group of %d messages", len(group))
	}
	if group := q.popGroup(10); len(group) != 1 {
		t.Fatalf("got a group of %d messages", len(group))
	}
	if got := queueMemory.Load() - before; got != 6000 {
		t.Fatalf("%d bytes counted, want 6000", got)
	}
	q.close()
	if got := queueMemory.Load() - before; got != 0 {
		t.Fatalf("%d bytes are still counted", got)
	}
}

func TestKeyGuessesAreLimited(t *testing.T) {
	g := &keyGuesses{addresses: make(map[string]*keyGuess)}
	now := time.Now()
	if !g.allow("a", "friend", true, now) {
		t.Fatal("a channel in use was refused")
	}
	for i := range keyGuessMax {
		if !g.allow("a", fmt.Sprint(i), false, now) {
			t.Fatalf("attempt %d was refused", i)
		}
	}
	if g.allow("a", "other", false, now) || g.allow("a", "found", true, now) {
		t.Fatal("the attempts are not limited, or tell which keys are in use")
	}
	if !g.allow("a", "3", false, now) || !g.allow("a", "friend", false, now) || !g.allow("b", "other", false, now) || !g.allow("", "other", false, now) {
		t.Fatal("a legitimate join was refused")
	}
	if !g.allow("a", "other", false, now.Add(keyGuessWindow+time.Second)) {
		t.Fatal("the address is refused forever")
	}
}

func TestMessagesArriveInOrderWhenGrouped(t *testing.T) {
	addr := startMuxServer(t, true)
	const count = 3000
	speaker, _ := joinRaw(t, addr, "group", connTypeSlave)
	_, raw := joinRaw(t, addr, "group", connTypeMaster)
	dialer := websocket.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	ws, _, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.WriteMessage(websocket.TextMessage, joinMessage("group", connTypeMaster)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	var burst bytes.Buffer
	for i := range count {
		fmt.Fprintf(&burst, "{\"type\":\"speak\",\"n\":%d,\"text\":%q}\n", i, strings.Repeat("é", i%400))
	}
	go func() { _, _ = speaker.Write(burst.Bytes()) }()
	for name, read := range map[string]func() ([]byte, error){
		"raw":       func() ([]byte, error) { return raw.ReadBytes('\n') },
		"websocket": func() ([]byte, error) { _, b, err := ws.ReadMessage(); return b, err },
	} {
		for i := 0; i < count; {
			b, err := read()
			if err != nil {
				t.Fatalf("%s: %v after %d messages", name, err, i)
			}
			var message struct {
				Type string `json:"type"`
				N    int    `json:"n"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(b, &message); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if message.Type != "speak" {
				continue
			}
			if message.N != i || message.Text != strings.Repeat("é", i%400) {
				t.Fatalf("%s: message %d instead of %d", name, message.N, i)
			}
			i++
		}
	}
}

func TestPollWaitsAfterDeliveringMessages(t *testing.T) {
	s := New("test")
	s.httpRelayPath = "/r"
	s.httpRelayManager = newHTTPRelayManager(defaultHTTPRelayConfig())
	session, token, err := s.httpRelayManager.create(httpRemoteAddr("192.0.2.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	poll := func(after int) (string, time.Duration) {
		request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/r/sessions/%s/messages?after=%d&wait=1", session.id, after), nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		start := time.Now()
		s.handleHTTPSession(response, request)
		return response.Body.String(), time.Since(start)
	}
	if err := session.enqueueOutbound([]byte(`{"type":"a"}`)); err != nil {
		t.Fatal(err)
	}
	if body, _ := poll(0); !strings.Contains(body, `"type":"a"`) {
		t.Fatal(body)
	}
	if body, elapsed := poll(1); elapsed < 900*time.Millisecond {
		t.Fatalf("an empty answer came after %v: %s", elapsed, body)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = session.enqueueOutbound([]byte(`{"type":"b"}`)) })
	if body, elapsed := poll(1); elapsed > 800*time.Millisecond || !strings.Contains(body, `"type":"b"`) {
		t.Fatalf("the message came after %v: %s", elapsed, body)
	}
}

func writeTestCertificate(t *testing.T, cert, key string) []byte {
	t.Helper()
	config, err := gen_cert()
	if err != nil {
		t.Fatal(err)
	}
	pair := config.Certificates[0]
	private, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if cert != "" {
		if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0o600); err != nil {
		t.Fatal(err)
	}
	return pair.Certificate[0]
}

func TestCertificateIsReplacedWithoutRestart(t *testing.T) {
	directory := t.TempDir()
	cert, key := filepath.Join(directory, "cert.pem"), filepath.Join(directory, "key.pem")
	first := writeTestCertificate(t, cert, key)
	files, err := loadCertificateFiles(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	served := func() []byte {
		pair, err := files.get(nil)
		if err != nil {
			t.Fatal(err)
		}
		return pair.Certificate[0]
	}
	later := func() { files.checked = time.Now().Add(-2 * certificateCheckInterval) }

	time.Sleep(20 * time.Millisecond)
	writeTestCertificate(t, "", key) // Only half of the renewal is done.
	later()
	if !bytes.Equal(served(), first) {
		t.Fatal("a certificate without its key was used")
	}
	second := writeTestCertificate(t, cert, key)
	later()
	if !bytes.Equal(served(), second) {
		t.Fatal("the new certificate is not used")
	}
}

func TestWatchdogChecksTheSharedPort(t *testing.T) {
	if err := probeServer(startMuxServer(t, true)); err != nil {
		t.Error(err)
	}
}

func TestWatchdogSeesWhetherTheServerAnswers(t *testing.T) {
	raw := startRawServer(t)
	if err := probeServer(raw.Addr()); err != nil {
		t.Error(err)
	}
	list, _ := snapshotClients()
	for _, c := range list {
		if c.s == raw {
			t.Error("a check became a client")
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	if probeServer(addr) == nil {
		t.Error("a closed port passed the check")
	}
}

func TestGeoCacheIsBounded(t *testing.T) {
	now := time.Now()
	geoCacheMu.Lock()
	defer geoCacheMu.Unlock()
	previous := geoCache
	defer func() { geoCache = previous }()
	geoCache = map[string]geoCacheEntry{"pending": {inFlight: true}}
	for i := range geoCacheMax {
		expires := now.Add(time.Hour)
		if i%2 == 0 {
			expires = now.Add(-time.Hour)
		}
		geoCache[fmt.Sprint(i)] = geoCacheEntry{expiresAt: expires}
	}
	purgeGeoCache(now)
	if len(geoCache) != geoCacheMax/2+1 {
		t.Fatalf("%d entries are left", len(geoCache))
	}
	if _, ok := geoCache["pending"]; !ok {
		t.Fatal("a lookup in progress was forgotten")
	}
}

func TestDashboardStreamEndsWithTheSession(t *testing.T) {
	token, err := createAdminSession()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/admin/events", nil)
	request.AddCookie(&http.Cookie{Name: adminSessionCookie, Value: token})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handleAdminEvents(httptest.NewRecorder(), request)
	}()
	time.Sleep(50 * time.Millisecond)
	deleteAdminSession(token)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the page is still updated after the logout")
	}
}
