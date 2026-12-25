package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

var (
	errHTTPConnClosed      = errors.New("http connection is closed")
	errHTTPWriteDeadline   = errors.New("http write deadline exceeded")
	errHTTPPendingLimit    = errors.New("http pending message limit exceeded")
	errHTTPMessageTooLarge = errors.New("http message too large")
	errHTTPPollActive      = errors.New("http poll already active")
	errHTTPSequenceInvalid = errors.New("invalid HTTP message sequence")
)

type httpRelayConfig struct {
	pollWait         time.Duration
	sessionTTL       time.Duration
	maxSessions      int
	maxSessionsPerIP int
	maxMessageBytes  int
	maxBatchMessages int
	// maxOutboundBacklog bounds how many messages may await acknowledgement.
	// It is deliberately much larger than maxBatchMessages: a batch bounds one
	// HTTP response, whereas the backlog has to absorb everything a peer sends
	// between two client acknowledgements, which the streaming transport only
	// issues every few seconds.
	maxOutboundBacklog int
	maxPendingBytes    int
	streamKeepalive    time.Duration
}

func defaultHTTPRelayConfig() httpRelayConfig {
	return httpRelayConfig{
		pollWait:           25 * time.Second,
		sessionTTL:         120 * time.Second,
		maxSessions:        1000,
		maxSessionsPerIP:   20,
		maxMessageBytes:    1 << 20,
		maxBatchMessages:   32,
		maxOutboundBacklog: 256,
		maxPendingBytes:    4 << 20,
		streamKeepalive:    15 * time.Second,
	}
}

// outboundBacklogLimit tolerates a configuration that predates
// maxOutboundBacklog, such as a zero value built by a test helper.
func (c httpRelayConfig) outboundBacklogLimit() int {
	if c.maxOutboundBacklog > 0 {
		return c.maxOutboundBacklog
	}
	return c.maxBatchMessages
}

type sequencedMessage struct {
	sequence uint64
	payload  []byte
}

type httpSequenceError struct {
	expected  uint64
	received  uint64
	duplicate bool
}

func (e *httpSequenceError) Error() string {
	if e.duplicate {
		return fmt.Sprintf("duplicate HTTP message sequence %d", e.received)
	}
	return fmt.Sprintf("expected HTTP message sequence %d, received %d", e.expected, e.received)
}

type httpRelayManager struct {
	mu          sync.Mutex
	sessions    map[string]*httpSession
	config      httpRelayConfig
	sweepCancel context.CancelFunc
	sweepOnce   sync.Once
}

func newHTTPRelayManager(config httpRelayConfig) *httpRelayManager {
	return &httpRelayManager{
		sessions: make(map[string]*httpSession),
		config:   config,
	}
}

func (m *httpRelayManager) create(remoteAddr net.Addr) (*httpSession, string, error) {
	m.expireInactive()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.config.maxSessions > 0 && len(m.sessions) >= m.config.maxSessions {
		return nil, "", errors.New("HTTP relay session limit reached")
	}
	if m.config.maxSessionsPerIP > 0 {
		ip := getIPFromAddr(remoteAddr)
		count := 0
		for _, session := range m.sessions {
			if getIPFromAddr(session.remoteAddr) == ip {
				count++
			}
		}
		if count >= m.config.maxSessionsPerIP {
			return nil, "", errors.New("HTTP relay per-IP session limit reached")
		}
	}

	for attempt := 0; attempt < 3; attempt++ {
		idBytes := make([]byte, 16)
		if _, err := rand.Read(idBytes); err != nil {
			return nil, "", err
		}
		tokenBytes := make([]byte, 32)
		if _, err := rand.Read(tokenBytes); err != nil {
			return nil, "", err
		}
		id := base64.RawURLEncoding.EncodeToString(idBytes)
		if _, exists := m.sessions[id]; exists {
			continue
		}
		session := newHTTPSession(id, sha256.Sum256(tokenBytes), remoteAddr, m)
		m.sessions[id] = session
		return session, base64.RawURLEncoding.EncodeToString(tokenBytes), nil
	}
	return nil, "", errors.New("unable to allocate an HTTP relay session identifier")
}

// get returns a session unless it has expired. The others are left to the
// periodic sweep: walking them all at each request would cost more and more.
func (m *httpRelayManager) get(id string) *httpSession {
	m.mu.Lock()
	session := m.sessions[id]
	m.mu.Unlock()
	if session == nil {
		return nil
	}
	session.mu.Lock()
	expired := m.config.sessionTTL > 0 && time.Since(session.lastActivity) > m.config.sessionTTL
	session.mu.Unlock()
	if expired {
		session.close()
		return nil
	}
	return session
}

func (m *httpRelayManager) start() {
	m.sweepOnce.Do(func() {
		interval := m.config.sessionTTL / 2
		if interval <= 0 {
			interval = time.Second
		}
		ctx, cancel := context.WithCancel(context.Background())
		m.mu.Lock()
		m.sweepCancel = cancel
		m.mu.Unlock()
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					m.expireInactive()
				case <-ctx.Done():
					return
				}
			}
		}()
	})
}

func (m *httpRelayManager) expireInactive() {
	ttl := m.config.sessionTTL
	if ttl <= 0 {
		return
	}
	cutoff := time.Now().Add(-ttl)
	m.mu.Lock()
	sessions := make([]*httpSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	expired := make([]*httpSession, 0)
	for _, session := range sessions {
		session.mu.Lock()
		lastActivity := session.lastActivity
		closed := session.closed
		session.mu.Unlock()
		if !closed && lastActivity.Before(cutoff) {
			expired = append(expired, session)
		}
	}
	for _, session := range expired {
		session.close()
	}
}

func (m *httpRelayManager) remove(session *httpSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, exists := m.sessions[session.id]; exists && current == session {
		delete(m.sessions, session.id)
	}
}

func (m *httpRelayManager) closeAll() {
	m.mu.Lock()
	cancel := m.sweepCancel
	m.sweepCancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.mu.Lock()
	sessions := make([]*httpSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
}

// httpReader is the request currently receiving the messages of a session.
type httpReader struct {
	replaced chan struct{} // Closed when another request takes over.
}

type httpSession struct {
	mu                   sync.Mutex
	id                   string
	tokenHash            [32]byte
	remoteAddr           net.Addr
	ctx                  context.Context
	cancel               context.CancelFunc
	inbound              chan []byte
	outbound             []sequencedMessage
	nextInboundSequence  uint64
	nextOutboundSequence uint64
	acknowledgedOutbound uint64
	// flushedOutbound is the last sequence written to a stream. Those messages
	// stay in outbound until the client confirms them, so that a stream cut in
	// between can resume without a hole, but they give way when room is needed.
	flushedOutbound      uint64
	pendingOutboundBytes int
	reader               *httpReader
	readLimit            int
	lastActivity         time.Time
	writeDeadline        time.Time
	notify               chan struct{}
	// drained is closed and replaced whenever the backlog shrinks, so that
	// writers waiting for room are all released at once.
	drained   chan struct{}
	closed    bool
	closeOnce sync.Once
	manager   *httpRelayManager
}

func newHTTPSession(id string, tokenHash [32]byte, remoteAddr net.Addr, manager *httpRelayManager) *httpSession {
	config := defaultHTTPRelayConfig()
	if manager != nil {
		config = manager.config
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &httpSession{
		id:           id,
		tokenHash:    tokenHash,
		remoteAddr:   remoteAddr,
		ctx:          ctx,
		cancel:       cancel,
		inbound:      make(chan []byte, config.maxBatchMessages),
		lastActivity: time.Now(),
		notify:       make(chan struct{}, 1),
		drained:      make(chan struct{}),
		manager:      manager,
	}
}

func (s *httpSession) config() httpRelayConfig {
	if s.manager != nil {
		return s.manager.config
	}
	return defaultHTTPRelayConfig()
}

func (s *httpSession) touch() {
	s.mu.Lock()
	s.lastActivity = time.Now()
	s.mu.Unlock()
}

func (s *httpSession) acceptInbound(sequence uint64, payload []byte) error {
	if sequence == 0 {
		return &httpSequenceError{expected: 1, received: sequence}
	}
	config := s.config()
	if len(payload) > config.maxMessageBytes {
		return errHTTPMessageTooLarge
	}
	payloadCopy := append([]byte(nil), payload...)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errHTTPConnClosed
	}
	if sequence <= s.nextInboundSequence {
		return &httpSequenceError{expected: s.nextInboundSequence + 1, received: sequence, duplicate: true}
	}
	expected := s.nextInboundSequence + 1
	if sequence != expected {
		return &httpSequenceError{expected: expected, received: sequence}
	}
	if len(s.inbound) >= cap(s.inbound) {
		return errHTTPPendingLimit
	}
	s.nextInboundSequence = sequence
	s.lastActivity = time.Now()
	s.inbound <- payloadCopy
	return nil
}

// enqueueOutbound appends a message to the backlog the reader drains. When the
// backlog is full it waits for room until the write deadline expires, the way a
// socket write blocks on a full send buffer. Failing immediately instead would
// make the relay close the session on any burst, because client.listen treats
// every write error as fatal.
func (s *httpSession) enqueueOutbound(payload []byte) error {
	config := s.config()
	backlogLimit := config.outboundBacklogLimit()
	payloadCopy := append([]byte(nil), payload...)
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return errHTTPConnClosed
		}
		deadline := s.writeDeadline
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			s.mu.Unlock()
			return errHTTPWriteDeadline
		}
		s.evictFlushed(backlogLimit, config.maxPendingBytes, len(payloadCopy))
		if len(s.outbound) < backlogLimit && s.pendingOutboundBytes+len(payloadCopy) <= config.maxPendingBytes {
			s.nextOutboundSequence++
			s.outbound = append(s.outbound, sequencedMessage{
				sequence: s.nextOutboundSequence,
				payload:  payloadCopy,
			})
			s.pendingOutboundBytes += len(payloadCopy)
			// Deliberately not refreshing lastActivity: only traffic coming
			// from the client (messages, acknowledgements, polls, streams)
			// proves it is still there. The relay writes a ping every
			// ping_sec seconds, so counting server writes as activity would
			// keep a session alive forever once its owner has vanished or
			// never joined.
			s.wakeReader()
			s.mu.Unlock()
			return nil
		}
		if deadline.IsZero() {
			// No deadline to bound the wait, so the caller keeps the historic
			// immediate rejection rather than blocking forever.
			s.mu.Unlock()
			return errHTTPPendingLimit
		}
		drained := s.drained
		s.mu.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-drained:
			timer.Stop()
		case <-timer.C:
			return errHTTPWriteDeadline
		case <-s.ctx.Done():
			timer.Stop()
			return errHTTPConnClosed
		}
	}
}

// evictFlushed drops the oldest messages already written to a stream, as many as
// needed to make room for a new one. The caller must hold the lock.
func (s *httpSession) evictFlushed(maxMessages, maxBytes, incoming int) {
	remove := 0
	for remove < len(s.outbound) && s.outbound[remove].sequence <= s.flushedOutbound &&
		(len(s.outbound)-remove >= maxMessages || s.pendingOutboundBytes+incoming > maxBytes) {
		s.pendingOutboundBytes -= len(s.outbound[remove].payload)
		remove++
	}
	if remove > 0 {
		s.outbound = append([]sequencedMessage(nil), s.outbound[remove:]...)
	}
}

// markFlushed records what a stream has written, and releases the writers waiting
// for room. A stream which has been replaced has no say anymore.
func (s *httpSession) markFlushed(reader *httpReader, sequence uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastActivity = time.Now()
	if s.reader != reader || sequence <= s.flushedOutbound {
		return
	}
	s.flushedOutbound = sequence
	close(s.drained)
	s.drained = make(chan struct{})
}

func (s *httpSession) acknowledgeOutbound(sequence uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sequence > s.nextOutboundSequence {
		return &httpSequenceError{expected: s.nextOutboundSequence, received: sequence}
	}
	if sequence <= s.acknowledgedOutbound {
		return nil
	}
	remove := 0
	for remove < len(s.outbound) && s.outbound[remove].sequence <= sequence {
		s.pendingOutboundBytes -= len(s.outbound[remove].payload)
		remove++
	}
	if remove > 0 {
		s.outbound = append([]sequencedMessage(nil), s.outbound[remove:]...)
		// Release every writer waiting for room in the backlog.
		close(s.drained)
		s.drained = make(chan struct{})
	}
	s.acknowledgedOutbound = sequence
	s.lastActivity = time.Now()
	return nil
}

func (s *httpSession) messagesAfter(after uint64, limit int) ([]sequencedMessage, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if after > s.nextOutboundSequence {
		return nil, s.nextOutboundSequence, &httpSequenceError{expected: s.nextOutboundSequence, received: after}
	}
	if limit <= 0 {
		limit = len(s.outbound)
	}
	messages := make([]sequencedMessage, 0, limit)
	for _, message := range s.outbound {
		if message.sequence <= after {
			continue
		}
		if len(messages) == limit {
			break
		}
		messages = append(messages, sequencedMessage{
			sequence: message.sequence,
			payload:  append([]byte(nil), message.payload...),
		})
	}
	return messages, s.nextOutboundSequence, nil
}

// beginPoll makes the calling request the reader of the session. There is one at
// a time. A poll is refused while another reader is active, which never lasts
// longer than a poll. A stream takes over instead: the previous one may be stuck
// on a vanished connection, and only the kernel timeout would end it.
func (s *httpSession) beginPoll(takeOver bool) (*httpReader, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errHTTPConnClosed
	}
	if s.reader != nil {
		if !takeOver {
			return nil, errHTTPPollActive
		}
		close(s.reader.replaced)
	}
	s.reader = &httpReader{replaced: make(chan struct{})}
	// Whatever an earlier stream wrote may be lost, only the client can tell.
	s.flushedOutbound = 0
	s.lastActivity = time.Now()
	return s.reader, nil
}

func (s *httpSession) endPoll(reader *httpReader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reader == reader {
		s.reader = nil
		return
	}
	// The replaced reader may have consumed a wake-up meant for its successor.
	s.wakeReader()
}

// wakeReader tells the reader that messages are waiting.
func (s *httpSession) wakeReader() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *httpSession) close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.cancel()
		if s.manager != nil {
			s.manager.remove(s)
		}
	})
}

type httpConn struct {
	session *httpSession
}

func newHTTPConn(session *httpSession) *httpConn {
	return &httpConn{session: session}
}

func (c *httpConn) ReadMessage() ([]byte, error) {
	select {
	case <-c.session.ctx.Done():
		return nil, io.EOF
	default:
	}
	select {
	case <-c.session.ctx.Done():
		return nil, io.EOF
	case payload := <-c.session.inbound:
		select {
		case <-c.session.ctx.Done():
			return nil, io.EOF
		default:
		}
		return payload, nil
	}
}

// accepts tells whether a message can be carried. Unlike with the other
// transports, it is embedded in a JSON document or an event, so one which is not
// valid JSON (Python happily writes NaN, for example) would spoil the whole
// response, again at every attempt. Such a message must be skipped, as must one
// which can never fit in the backlog.
func (c *httpConn) accepts(payload []byte) bool {
	if !isJSONObject(payload) {
		Log(LOG_DEBUG, "Skipping a message which is not a valid JSON object for an HTTPS session.")
		return false
	}
	if len(payload) > c.session.config().maxPendingBytes {
		Log(LOG_CONNECTION, "Skipping a message of "+strconv.Itoa(len(payload))+" bytes, too large for an HTTPS session.")
		return false
	}
	return true
}

func (c *httpConn) WriteMessage(payload []byte) error {
	return c.session.enqueueOutbound(payload)
}

// SetReadLimit lets the request handlers bound what they read.
func (c *httpConn) SetReadLimit(limit int) {
	c.session.mu.Lock()
	defer c.session.mu.Unlock()
	c.session.readLimit = limit
}

func (c *httpConn) SetWriteDeadline(deadline time.Time) error {
	c.session.mu.Lock()
	defer c.session.mu.Unlock()
	if c.session.closed {
		return errHTTPConnClosed
	}
	c.session.writeDeadline = deadline
	return nil
}

func (c *httpConn) Close() error {
	c.session.close()
	return nil
}

func (c *httpConn) RemoteAddr() net.Addr {
	return c.session.remoteAddr
}
