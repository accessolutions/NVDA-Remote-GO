package server

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"slices"
	"time"

	"github.com/gorilla/websocket"
)

// MessageConn abstracts the underlying connection so that the client logic can
// work identically over a raw TLS stream (newline delimited framing) or over a
// WebSocket connection (one message per WebSocket text frame).
type MessageConn interface {
	// ReadMessage reads a single, complete protocol message. The returned bytes
	// do not include any framing (such as the newline terminator).
	ReadMessage() ([]byte, error)
	// WriteMessage writes a single, complete protocol message, adding any framing
	// required by the underlying transport.
	WriteMessage(b []byte) error
	// SetReadLimit bounds the size of the messages read from now on. Reading a
	// larger one fails. It must be called from the reading goroutine.
	SetReadLimit(limit int)
	// SetWriteDeadline sets the deadline for future WriteMessage calls.
	SetWriteDeadline(t time.Time) error
	// Close closes the underlying connection.
	Close() error
	// RemoteAddr returns the remote network address.
	RemoteAddr() net.Addr
}

// rawConn implements MessageConn over a raw (TLS) net.Conn using a single byte
// terminator to delimit messages. This preserves the historic NVDA Remote wire
// format.
type rawConn struct {
	conn       net.Conn
	reader     *bufio.Reader
	terminator byte
	limit      int
	budget     messageBudget
}

// Largest group of messages written at once.
const maxGroupBytes = 32 << 10

var errMessageTooLarge = errors.New("the message exceeds the size limit")

func newRawConn(conn net.Conn, terminator byte) *rawConn {
	return newRawConnWithReader(conn, nil, terminator)
}

// newRawConnWithReader builds a rawConn around a buffered reader that may
// already hold bytes read from the connection, such as the bytes consumed while
// detecting which protocol the client speaks. Passing the very same reader is
// mandatory, since recreating one would silently drop those bytes.
func newRawConnWithReader(conn net.Conn, reader *bufio.Reader, terminator byte) *rawConn {
	if reader == nil {
		reader = bufio.NewReader(conn)
	}
	raw := &rawConn{
		conn:       conn,
		reader:     reader,
		terminator: terminator,
	}
	if conn != nil {
		raw.budget.address = addressKey(getIP(conn))
	}
	return raw
}

func (r *rawConn) ReadMessage() ([]byte, error) {
	r.budget.release()
	var message []byte
	for {
		part, err := r.reader.ReadSlice(r.terminator)
		if r.limit > 0 && len(message)+len(part) > r.limit {
			return nil, errMessageTooLarge
		}
		if err := r.budget.grow(len(part)); err != nil {
			return nil, err
		}
		// The slice belongs to the reader, so it has to be copied.
		message = append(message, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return bytes.TrimRight(message, string(r.terminator)), nil
	}
}

func (r *rawConn) SetReadLimit(limit int) {
	r.limit = limit
}

func (r *rawConn) releaseMemory() {
	r.budget.release()
}

// WriteGroup writes several messages at once: each separate write costs an
// encryption record and a system call, far more than the message itself.
func (r *rawConn) WriteGroup(messages [][]byte) error {
	size := 0
	for _, b := range messages {
		size += len(b) + 1
	}
	framed := make([]byte, 0, size)
	for _, b := range messages {
		framed = append(append(framed, b...), r.terminator)
	}
	_, err := r.conn.Write(framed)
	return err
}

func (r *rawConn) WriteMessage(b []byte) error {
	// The same slice is sent to several clients at once, so the terminator must
	// be added to a copy rather than written in its spare capacity.
	framed := make([]byte, len(b)+1)
	copy(framed, b)
	framed[len(b)] = r.terminator
	_, err := r.conn.Write(framed)
	return err
}

func (r *rawConn) SetWriteDeadline(t time.Time) error {
	return r.conn.SetWriteDeadline(t)
}

func (r *rawConn) Close() error {
	return r.conn.Close()
}

func (r *rawConn) RemoteAddr() net.Addr {
	return r.conn.RemoteAddr()
}

// wsConn implements MessageConn over a gorilla/websocket connection. Each
// protocol message is carried in a single WebSocket text frame, so no newline
// framing is used.
type wsConn struct {
	conn   *websocket.Conn
	budget messageBudget
}

func newWSConn(conn *websocket.Conn) *wsConn {
	return &wsConn{conn: conn, budget: messageBudget{address: addressKey(getIPFromAddr(conn.RemoteAddr()))}}
}

func (w *wsConn) ReadMessage() ([]byte, error) {
	w.budget.release()
	_, reader, err := w.conn.NextReader()
	if err != nil {
		return nil, err
	}
	var message []byte
	for {
		if len(message) == cap(message) {
			message = slices.Grow(message, max(512, len(message)/4))
		}
		n, err := reader.Read(message[len(message):cap(message)])
		message = message[:len(message)+n]
		if budgetErr := w.budget.grow(n); budgetErr != nil {
			return nil, budgetErr
		}
		if errors.Is(err, io.EOF) {
			return bytes.TrimRight(message, "\n"), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (w *wsConn) releaseMemory() {
	w.budget.release()
}

// WriteGroup sends each message in its own frame, but all in one write when the
// connection allows it.
func (w *wsConn) WriteGroup(messages [][]byte) error {
	conn, ok := w.conn.NetConn().(*peekedConn)
	if ok {
		conn.hold()
	}
	var err error
	for _, b := range messages {
		if err = w.WriteMessage(b); err != nil {
			break
		}
	}
	if ok {
		if flushErr := conn.flush(); err == nil {
			err = flushErr
		}
	}
	return err
}

func (w *wsConn) WriteMessage(b []byte) error {
	return w.conn.WriteMessage(websocket.TextMessage, b)
}

func (w *wsConn) SetReadLimit(limit int) {
	w.conn.SetReadLimit(int64(limit))
}

func (w *wsConn) SetWriteDeadline(t time.Time) error {
	return w.conn.SetWriteDeadline(t)
}

func (w *wsConn) Close() error {
	return w.conn.Close()
}

func (w *wsConn) RemoteAddr() net.Addr {
	return w.conn.RemoteAddr()
}
