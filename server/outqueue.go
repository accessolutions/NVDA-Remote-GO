package server

import "sync"

// Limits of the queue holding what a client has not received yet. They are
// deliberately generous: a client is only cut when it is hopelessly late, or
// when a single write exceeds its deadline.
const (
	outQueueMaxMessages = 4096
	outQueueMaxBytes    = 32 << 20
)

// outQueue holds the messages waiting to be written to one client.
//
// Adding a message never blocks. The previous design used a channel of 100
// messages: once it was full, whoever was talking to a slow client waited for
// it, which froze the healthy members of the channel along with it.
type outQueue struct {
	mu       sync.Mutex
	messages [][]byte
	bytes    int
	closed   bool
	wake     chan struct{}
}

func newOutQueue() *outQueue {
	return &outQueue{wake: make(chan struct{}, 1)}
}

// push queues a message. It reports false when the client is too far behind. A
// message larger than the limit is accepted when nothing excessive is waiting
// already, so that a big clipboard or file is not refused by itself.
func (q *outQueue) push(b []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return true
	}
	if len(q.messages) >= outQueueMaxMessages || q.bytes >= outQueueMaxBytes {
		return false
	}
	q.messages = append(q.messages, b)
	q.bytes += len(b)
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

// pop removes the oldest message, or returns nil when the queue is empty.
func (q *outQueue) pop() []byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.messages) == 0 {
		return nil
	}
	b := q.messages[0]
	q.messages[0] = nil
	q.messages = q.messages[1:]
	q.bytes -= len(b)
	if len(q.messages) == 0 {
		q.messages = nil
	}
	return b
}

// close drops what is left and ignores every later message.
func (q *outQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.messages = nil
	q.bytes = 0
}
