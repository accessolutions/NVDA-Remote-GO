package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"time"
)

// The server checks from time to time that it still answers, through the very
// path of its clients. A supervisor only restarts a process which ends: one
// which is blocked would stay up, refusing everybody, until someone notices.
const (
	watchdogInterval = 30 * time.Second
	watchdogTimeout  = 20 * time.Second
	watchdogFailures = 5
)

// watchdogName is the TLS server name of these checks. It cannot exist on the
// Internet. Asking for it only tells that the server works.
const watchdogName = "watchdog.invalid"

// answerWatchdog replies to a check. It reports whether the connection was one.
func answerWatchdog(conn net.Conn) bool {
	secure, ok := conn.(*tls.Conn)
	if !ok || secure.ConnectionState().ServerName != watchdogName {
		return false
	}
	defer conn.Close()
	// Goes through the lock every client needs.
	snapshotClients()
	_ = conn.SetDeadline(time.Now().Add(watchdogTimeout))
	_, _ = conn.Write([]byte("ok"))
	return true
}

func probeServer(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdogTimeout)
	defer cancel()
	dialer := tls.Dialer{Config: &tls.Config{
		ServerName: watchdogName,
		// Nothing is exchanged: the certificate, made for another name, is not
		// what is being checked.
		InsecureSkipVerify: true,
	}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(watchdogTimeout))
	answer := make([]byte, 2)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return err
	}
	if string(answer) != "ok" {
		return errors.New("unexpected answer")
	}
	return nil
}

// watch ends the process when a listener stays without answer, so that the
// supervisor starts it again.
func watch(servers []*Server) {
	failures := make([]int, len(servers))
	for {
		time.Sleep(watchdogInterval)
		if mctx.Err() != nil {
			return
		}
		for i, s := range servers {
			err := probeServer(s.Addr())
			if err == nil {
				failures[i] = 0
				continue
			}
			if mctx.Err() != nil {
				return
			}
			failures[i]++
			Log_error("The server does not answer at " + s.Addr() + ": " + err.Error())
			if failures[i] >= watchdogFailures {
				stacks := make([]byte, 1<<20)
				stacks = stacks[:runtime.Stack(stacks, true)]
				Log_error("The server is blocked. Stopping it so that it can be started again.\n" + string(stacks))
				os.Exit(3)
			}
		}
	}
}
