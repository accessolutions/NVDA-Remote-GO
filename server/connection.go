/*
MIT License

Copyright (c) 2016 firstrow@gmail.com

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
*/

package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"time"
)

// TCP server.
type Server struct {
	sync.Mutex
	sync.WaitGroup
	address            string // Address to open connection: localhost:9999
	resolved           string // Address the listener is actually bound to.
	config             *tls.Config
	messageTerminator  byte
	joinTimeout        time.Duration // See the constant of the same name.
	websocket          bool
	wsPath             string
	rawFallback        bool
	httpRelayEnabled   bool
	httpRelayPath      string
	httpRelayV2Enabled bool
	httpRelayV2Path    string
	httpRelayManager   *httpRelayManager
	ctx                context.Context
	Stop               context.CancelFunc
}

var (
	mctx            context.Context
	StopServers     context.CancelFunc
	msl             sync.Mutex
	stoppingServers bool = false
)

func init() {
	mctx, StopServers = context.WithCancel(context.Background())
}

// Set message terminator.
func (s *Server) MessageTerminator(terminator byte) {
	s.Lock()
	defer s.Unlock()
	s.messageTerminator = terminator
}

// Listen starts network server.
func (s *Server) Listen() error {
	s.Lock()
	isWebsocket := s.websocket
	s.Unlock()
	if isWebsocket {
		return s.listenWebSocket()
	}
	s.Lock()
	var listener net.Listener
	var err error
	config := s.config
	address := s.address
	s.Unlock()
	if config == nil {
		listener, err = listenTCP(address)
	} else {
		listener, err = listenTLS(address, config)
	}
	if err != nil {
		return err
	}
	s.Lock()
	s.resolved = listener.Addr().String()
	s.ctx, s.Stop = context.WithCancel(mctx)
	s.Add(1)
	s.Unlock()
	go s.accept(listener)
	return err
}

// Addr returns the address the listener is actually bound to, which differs from
// the configured address when port 0 is used. It is empty before Listen starts.
func (s *Server) Addr() string {
	s.Lock()
	defer s.Unlock()
	return s.resolved
}

func (s *Server) accept(listener net.Listener) {
	s.Lock()
	address := s.address
	s.Unlock()
	// Stopping our server.
	go func() {
		<-s.ctx.Done()
		msl.Lock()
		if !stoppingServers {
			Log(LOG_DEBUG, "The server at "+address+" has received a signal to stop.")
		}
		msl.Unlock()
		listener.Close()
		s.listenerStopped()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			msl.Lock()
			if !stoppingServers {
				Log(LOG_DEBUG, "Error accepting connections on the server at "+address+"\r\n"+err.Error()+"\r\nStopping server.")
			}
			msl.Unlock()
			s.Stop()
			break
		}
		go s.serveRaw(conn)
	}
}

// serveRaw completes the TLS handshake, then runs the client. A connection which
// never finishes its handshake is closed without ever becoming a client.
func (s *Server) serveRaw(conn net.Conn) {
	defer containConn(conn)
	if tc, ok := conn.(*tls.Conn); ok {
		ctx, cancel := context.WithTimeout(s.ctx, protocolDetectTimeout)
		err := tc.HandshakeContext(ctx)
		cancel()
		if err != nil {
			conn.Close()
			Log(LOG_DEBUG, "Closing the connection from "+getIP(conn)+", the TLS handshake failed.\r\n"+err.Error())
			return
		}
	}
	if answerWatchdog(conn) {
		return
	}
	if reason := connectionRefusal(getIP(conn)); reason != "" {
		logRefusedConnection(getIP(conn), "tcp", reason)
		conn.Close()
		return
	}
	if client := s.newRawClient(conn, nil); client != nil {
		client.listen()
	}
}

// register attaches a new client to the server. It returns nil, after closing
// the connection, when the server is stopping.
func (s *Server) register(conn MessageConn, remoteAddr net.Addr, protocol string) *Client {
	s.Lock()
	if s.ctx == nil {
		s.ctx = context.Background()
	}
	if s.ctx.Err() != nil {
		s.Unlock()
		_ = conn.Close()
		return nil
	}
	client := &Client{
		conn:              conn,
		ip:                getIPFromAddr(remoteAddr),
		port:              getPortFromAddr(remoteAddr),
		protocol:          protocol,
		connectedAt:       time.Now(),
		s:                 s,
		messageTerminator: s.messageTerminator,
		out:               newOutQueue(),
	}
	client.ctx, client.Close = context.WithCancel(s.ctx)
	s.Add(1)
	s.Unlock()
	AddClient(client)
	return client
}

// listenerStopped releases the part of the wait group held by a listener, once
// no client can be registered anymore.
func (s *Server) listenerStopped() {
	s.Lock()
	defer s.Unlock()
	s.Done()
}

// newRawClient registers a connection that speaks the historic newline delimited
// NVDA Remote protocol. The reader may be nil, or may be a buffered reader that
// already holds bytes read from the connection during protocol detection. The
// returned client is registered but not started, the caller must run listen. It is
// nil when the server is stopping.
func (s *Server) newRawClient(conn net.Conn, reader *bufio.Reader) *Client {
	s.Lock()
	terminator := s.messageTerminator
	s.Unlock()
	return s.register(newRawConnWithReader(conn, reader, terminator), conn.RemoteAddr(), "tcp")
}

func (s *Server) newHTTPClient(conn MessageConn, remoteAddr net.Addr) *Client {
	return s.register(conn, remoteAddr, "https")
}

// Creates new tcp server instance.
func New(address string) *Server {
	server := &Server{
		address:           address,
		messageTerminator: '\n',
		joinTimeout:       joinTimeout,
	}

	return server
}

func NewWithTLSConfig(address string, config *tls.Config) *Server {
	server := New(address)
	server.config = config
	return server
}

// NewWebSocketServer creates a new server instance that accepts WebSocket
// connections over HTTPS on the given address and path. Unless the raw fallback
// is disabled, the same address also accepts the historic newline delimited
// NVDA Remote protocol, so that older clients keep working on port 443.
func NewWebSocketServer(address string, config *tls.Config, path string) *Server {
	server := NewWithTLSConfig(address, config)
	server.websocket = true
	if path == "" {
		path = "/"
	}
	server.wsPath = path
	server.rawFallback = wsRaw
	server.httpRelayPath = "/remote/http/v1"
	server.httpRelayManager = newHTTPRelayManager(defaultHTTPRelayConfig())
	return server
}

func getIP(c net.Conn) string {
	ip, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		return ""
	}
	return strings.Trim(ip, "[]")
}
