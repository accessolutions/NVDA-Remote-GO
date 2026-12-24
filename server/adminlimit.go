package server

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Limits on the attempts to log in to the dashboard. Besides protecting the
// password, they protect the relay itself: verifying a bcrypt hash is slow by
// design, so a flood of attempts would take the processor away from the clients.
const (
	loginMaxFailures = 10
	loginWindow      = 15 * time.Minute
	loginMaxTracked  = 10000
)

type loginFailures struct {
	count int
	until time.Time // When the failures are forgotten.
}

// loginLimiter counts the recent failures of each address.
type loginLimiter struct {
	mu       sync.Mutex
	failures map[string]loginFailures
	verify   chan struct{} // Bounds the verifications running at once.
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{failures: make(map[string]loginFailures), verify: make(chan struct{}, 1)}
}

var adminLogins = newLoginLimiter()

// reserve counts an attempt as failed before its verification, so that parallel
// attempts cannot get around the limit. It returns how long to wait when the
// address has no attempt left.
func (l *loginLimiter) reserve(ip string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.failures[ip]
	if now.After(entry.until) {
		entry = loginFailures{until: now.Add(loginWindow)}
	}
	if entry.count >= loginMaxFailures {
		return entry.until.Sub(now), false
	}
	if len(l.failures) >= loginMaxTracked {
		for key, other := range l.failures {
			if now.After(other.until) || len(l.failures) >= loginMaxTracked {
				delete(l.failures, key)
			}
		}
	}
	entry.count++
	l.failures[ip] = entry
	return 0, true
}

// succeeded forgets the failures of an address.
func (l *loginLimiter) succeeded(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

// checkAdminLogin verifies the credentials of a login request, within the
// limits. It writes the refusal itself when the address must wait.
func checkAdminLogin(w http.ResponseWriter, r *http.Request, user, password string) (valid, answered bool) {
	ip := getIPFromAddr(httpRemoteAddr(r.RemoteAddr))
	wait, allowed := adminLogins.reserve(ip, time.Now())
	if !allowed {
		Log(LOG_CONNECTION, "Refused a dashboard login from "+ip+": too many failed attempts.")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(adminLoginHTML("Trop de tentatives. Réessayez dans " + strconv.Itoa(int(wait.Minutes())+1) + " minutes.")))
		return false, true
	}
	select {
	case adminLogins.verify <- struct{}{}:
	case <-r.Context().Done():
		return false, true
	}
	valid = checkAdminCredentials(user, password)
	<-adminLogins.verify
	if valid {
		adminLogins.succeeded(ip)
	}
	return valid, false
}
