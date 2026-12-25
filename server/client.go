package server

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"
)

var ping_msg = []byte(`{"type":"ping"}`)

// A ping every 30 seconds costs sixteen bytes and gives a vanished client a
// chance to be noticed quickly: its acknowledgement never comes, and the dead
// peer timeout of the connection fails the write. See listen.go.
const ping_sec int = 30

const write_sec int = 8

// joinTimeout bounds how long a connection may stay without joining a channel.
// Genuine clients join as soon as they are connected.
const joinTimeout = 60 * time.Second

// Largest message accepted from a client. Before it joins a channel, a client
// has nothing long to say, and anybody can connect. Afterwards the limit leaves
// room for a whole clipboard or a file sent in one piece by older clients.
const (
	maxMessageBeforeJoin = 256 << 10
	maxMessageAfterJoin  = 64 << 20
)

type Client struct {
	sync.Mutex
	conn              MessageConn
	messageTerminator byte
	connectionType    string
	id                int
	version           int
	ip                string
	port              int
	protocol          string
	connectedAt       time.Time
	lastReceived      time.Time
	c                 *ClientChannel
	auth              bool
	ctx               context.Context
	Close             context.CancelFunc
	s                 *Server
	closed            bool
	out               *outQueue
	capabilities      []string
	historyID         int64
	sigCount          int
	sigWindow         time.Time
}

func (c *Client) ClearChannel() {
	defer c.Unlock()
	c.Lock()
	c.c = nil
}

func (c *Client) SetChannel(clientChannel *ClientChannel) {
	defer c.Unlock()
	c.Lock()
	c.c = clientChannel
}

func (c *Client) GetChannel() *ClientChannel {
	defer c.Unlock()
	c.Lock()
	return c.c
}

func (c *Client) GetID() int {
	defer c.Unlock()
	c.Lock()
	return c.id
}

func (c *Client) SetID(id int) {
	defer c.Unlock()
	c.Lock()
	c.id = id
}

func (c *Client) GetAuthorized() bool {
	defer c.Unlock()
	c.Lock()
	return c.auth
}

func (c *Client) SetAuthorized(auth bool) {
	defer c.Unlock()
	c.Lock()
	c.auth = auth
}

func (c *Client) GetIP() string {
	defer c.Unlock()
	c.Lock()
	return c.ip
}

func (c *Client) GetConnectionType() string {
	defer c.Unlock()
	c.Lock()
	return c.connectionType
}

func (c *Client) SetConnectionType(ctype string) {
	defer c.Unlock()
	c.Lock()
	c.connectionType = ctype
}

func (c *Client) GetPort() int {
	defer c.Unlock()
	c.Lock()
	return c.port
}

func (c *Client) GetProtocol() string {
	defer c.Unlock()
	c.Lock()
	return c.protocol
}

func (c *Client) GetConnectedAt() time.Time {
	defer c.Unlock()
	c.Lock()
	return c.connectedAt
}

// GetLastReceived returns when the client last sent anything, or the zero time
// when nothing has been received yet.
func (c *Client) GetLastReceived() time.Time {
	defer c.Unlock()
	c.Lock()
	return c.lastReceived
}

func (c *Client) markReceived() {
	defer c.Unlock()
	c.Lock()
	c.lastReceived = time.Now()
}

func (c *Client) GetVersion() int {
	defer c.Unlock()
	c.Lock()
	return c.version
}

func (c *Client) SetVersion(version int) {
	defer c.Unlock()
	c.Lock()
	c.version = version
}

// SetCapabilities records the optional feature set advertised by the client.
func (c *Client) SetCapabilities(capabilities []string) {
	defer c.Unlock()
	c.Lock()
	c.capabilities = capabilities
}

// GetCapabilities returns a copy of the feature set advertised by the client.
func (c *Client) GetCapabilities() []string {
	defer c.Unlock()
	c.Lock()
	if len(c.capabilities) == 0 {
		return nil
	}
	capabilities := make([]string, len(c.capabilities))
	copy(capabilities, c.capabilities)
	return capabilities
}

// HasCapability reports whether the client advertised the given feature.
func (c *Client) HasCapability(capability string) bool {
	defer c.Unlock()
	c.Lock()
	for _, v := range c.capabilities {
		if v == capability {
			return true
		}
	}
	return false
}

// AllowSignaling implements a fixed window rate limit on signaling messages so
// that a single client cannot flood a peer.
func (c *Client) AllowSignaling() bool {
	defer c.Unlock()
	c.Lock()
	now := time.Now()
	if now.Sub(c.sigWindow) > signalingWindow {
		c.sigWindow = now
		c.sigCount = 0
	}
	c.sigCount++
	return c.sigCount <= signalingWindowMax
}

// writeTimeout bounds one write. The base delay suits the small messages which
// make up nearly all the traffic; large ones get time in proportion, counting on
// at least 128 KiB per second, so a file is not cut on a slow but working link.
func writeTimeout(size int) time.Duration {
	return time.Duration(write_sec)*time.Second + time.Duration(size/(128<<10))*time.Second
}

// write sends one message over the connection.
func (c *Client) write(b []byte) error {
	if filter, ok := c.conn.(interface{ accepts([]byte) bool }); ok && !filter.accepts(b) {
		return nil
	}
	if loglevel >= LOG_PROTOCOL {
		Log(LOG_PROTOCOL, "Data sent to client "+strconv.Itoa(c.GetID())+"\r\n"+string(b))
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout(len(b)))); err != nil {
		return err
	}
	return c.conn.WriteMessage(b)
}

// writeGroup sends several messages, in a single write when possible.
func (c *Client) writeGroup(messages [][]byte) error {
	writer, ok := c.conn.(interface{ WriteGroup([][]byte) error })
	if !ok || len(messages) == 1 || loglevel >= LOG_PROTOCOL {
		for _, b := range messages {
			if err := c.write(b); err != nil {
				return err
			}
		}
		return nil
	}
	size := 0
	for _, b := range messages {
		size += len(b)
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout(size))); err != nil {
		return err
	}
	return writer.WriteGroup(messages)
}

// writeLoop is the only place writing protocol messages to the connection. It
// also pings an idle client, and cuts one which never joins a channel.
func (c *Client) writeLoop() {
	defer contain(clientLabel(c))
	defer c.Close()
	ping := time.NewTicker(time.Duration(ping_sec) * time.Second)
	defer ping.Stop()
	join := time.NewTimer(c.s.joinTimeout)
	defer join.Stop()
	for {
		var group [][]byte
		select {
		case <-c.ctx.Done():
			return
		case <-join.C:
			if c.GetChannel() == nil {
				Log(LOG_CONNECTION, "Client "+strconv.Itoa(c.GetID())+" has not joined any channel in time. Closing connection.")
				c.Close()
				return
			}
			continue
		case <-ping.C:
			group = [][]byte{ping_msg}
		case <-c.out.wake:
			group = c.out.popGroup(maxGroupBytes)
		}
		for group != nil {
			if err := c.writeGroup(group); err != nil {
				Log(LOG_DEBUG, "Error sending message to client "+strconv.Itoa(c.GetID())+".\r\n"+err.Error()+"\r\nClosing connection.")
				c.Close()
				return
			}
			ping.Reset(time.Duration(ping_sec) * time.Second)
			if c.ctx.Err() != nil {
				return
			}
			group = c.out.popGroup(maxGroupBytes)
		}
	}
}

// closeOnDone closes the connection as soon as the client is told to stop. It
// must never wait for anything else: closing the connection is what releases a
// blocked read or write.
func (c *Client) closeOnDone() {
	defer contain(clientLabel(c))
	c.Lock()
	c.closed = true
	c.Unlock()
	c.out.close()
	_ = c.conn.Close()
}

func (c *Client) isClosed() bool {
	c.Lock()
	defer c.Unlock()
	return c.closed
}

// Handle client data.
func (c *Client) listen() {
	defer c.s.Done()
	defer contain(clientLabel(c))
	defer RemoveClient(c)
	defer c.Close()
	if budget, ok := c.conn.(interface{ releaseMemory() }); ok {
		defer budget.releaseMemory()
	}
	c.conn.SetReadLimit(maxMessageBeforeJoin)
	context.AfterFunc(c.ctx, c.closeOnDone)
	go c.writeLoop()
	joined := false
	for {
		message, err := c.conn.ReadMessage()
		if err != nil {
			if !c.isClosed() && !errors.Is(err, io.EOF) {
				Log(LOG_DEBUG, "Error receiving message from client "+strconv.Itoa(c.GetID())+".\r\n"+err.Error()+"\r\nClosing connection.")
			}
			return
		}
		c.markReceived()
		if len(message) == 0 {
			continue
		}
		if loglevel >= LOG_PROTOCOL {
			Log(LOG_PROTOCOL, "Data received from client "+strconv.Itoa(c.GetID())+"\r\n"+string(message))
		}
		if !MessageReceived(c, message) {
			return
		}
		if !joined && c.GetChannel() != nil {
			joined = true
			c.conn.SetReadLimit(maxMessageAfterJoin)
		}
	}
}

// Send queues bytes for the client. It never blocks, and must not: callers may
// hold the lock of a channel. A client too far behind is disconnected.
func (c *Client) Send(b []byte) {
	if len(b) == 0 || c.out == nil {
		return
	}
	if !c.out.push(b) {
		Log(LOG_CONNECTION, "Client "+strconv.Itoa(c.GetID())+" is too slow to receive its messages. Closing connection.")
		c.Close()
	}
}
