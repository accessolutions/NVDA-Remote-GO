package server

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

// A client which vanishes without closing its connection (network cut, computer
// put to sleep, mobile link renegotiated) leaves a half-open TCP connection
// behind. Without help from the kernel, it is only noticed when a write finally
// fails, after the TCP retransmissions give up: about fifteen minutes on Linux
// with the default tcp_retries2. Meanwhile the client has long reconnected and
// the dashboard shows the same computer twice.
//
// Two settings bound that delay on every accepted connection:
//   - keep-alive probes detect an unreachable peer on an idle connection in
//     keepAliveIdle + keepAliveCount*keepAliveInterval, about 35 seconds;
//   - TCP_USER_TIMEOUT makes a write whose data is never acknowledged (the
//     periodic ping, speech, the keep-alive of an HTTPS stream) fail after
//     deadPeerTimeout instead of after the retransmissions give up.
const (
	keepAliveIdle     = 15 * time.Second
	keepAliveInterval = 5 * time.Second
	keepAliveCount    = 4
	deadPeerTimeout   = 60 * time.Second
)

// Pace of the attempts after a failure to accept a connection: about a minute in
// total before giving up.
const (
	acceptRetryMin    = 5 * time.Millisecond
	acceptRetryMax    = time.Second
	acceptMaxFailures = 60
)

// listenTCP opens a TCP listener whose accepted connections give up on a
// vanished peer within about a minute.
func listenTCP(address string) (net.Listener, error) {
	config := net.ListenConfig{
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     keepAliveIdle,
			Interval: keepAliveInterval,
			Count:    keepAliveCount,
		},
	}
	listener, err := config.Listen(context.Background(), "tcp", address)
	if err != nil {
		return nil, err
	}
	return &tunedListener{Listener: listener}, nil
}

// tunedListener applies the dead peer timeout to every connection it accepts.
type tunedListener struct {
	net.Listener
	warnOnce sync.Once
}

// Accept waits for the next connection. An error such as running out of file
// descriptors goes away by itself, so it is retried: giving up at once would
// close the port for good and disconnect everyone on it. If the listener really
// is broken, the whole server stops so that its supervisor starts it again,
// rather than staying up with a dead port.
func (l *tunedListener) Accept() (net.Conn, error) {
	delay := acceptRetryMin
	var conn net.Conn
	for failures := 0; ; {
		var err error
		if conn, err = l.Listener.Accept(); err == nil {
			break
		}
		if errors.Is(err, net.ErrClosed) {
			return nil, err
		}
		failures++
		if failures > acceptMaxFailures {
			Log_error("The listener at " + l.Addr().String() + " keeps failing. Stopping the server.\r\n" + err.Error())
			StopServers()
			return nil, err
		}
		Log(LOG_INFO, "Warning: unable to accept a connection at "+l.Addr().String()+", trying again. "+err.Error())
		time.Sleep(delay)
		delay = min(delay*2, acceptRetryMax)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := setDeadPeerTimeout(tcp, deadPeerTimeout); err != nil {
			l.warnOnce.Do(func() {
				Log(LOG_DEBUG, "Unable to set the dead peer timeout on accepted connections: "+err.Error())
			})
		}
	}
	return conn, nil
}
