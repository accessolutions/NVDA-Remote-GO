package server

import (
	"crypto/tls"
	"crypto/x509"
	"os"
	"sync"
	"time"
)

const (
	certificateCheckInterval = time.Minute
	certificateWarning       = 14 * 24 * time.Hour
)

// certificateFiles serves a certificate kept in files, and notices when they are
// replaced. A renewal then reaches the new connections by itself, without a
// restart which would disconnect everybody.
type certificateFiles struct {
	cert, key string

	mu      sync.Mutex
	current *tls.Certificate
	stamps  [2]fileStamp
	checked time.Time
	warned  time.Time
}

type fileStamp struct {
	modified time.Time
	size     int64
}

func stampOf(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{info.ModTime(), info.Size()}, nil
}

func loadCertificateFiles(cert, key string) (*certificateFiles, error) {
	c := &certificateFiles{cert: cert, key: key}
	if err := c.load(); err != nil {
		return nil, err
	}
	c.checked = time.Now()
	c.warnExpiry(c.checked)
	return c, nil
}

// load reads the files. The certificate in use only changes when both files are
// valid and belong together, which is not the case in the middle of a renewal.
func (c *certificateFiles) load() error {
	var stamps [2]fileStamp
	for i, path := range []string{c.cert, c.key} {
		stamp, err := stampOf(path)
		if err != nil {
			return err
		}
		stamps[i] = stamp
	}
	pair, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		return err
	}
	if pair.Leaf == nil {
		if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return err
		}
	}
	c.current, c.stamps = &pair, stamps
	return nil
}

func (c *certificateFiles) changed() bool {
	for i, path := range []string{c.cert, c.key} {
		if stamp, err := stampOf(path); err != nil || stamp != c.stamps[i] {
			return true
		}
	}
	return false
}

// refresh looks at the files at most once per interval.
func (c *certificateFiles) refresh(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.checked) < certificateCheckInterval {
		return
	}
	c.checked = now
	if c.changed() {
		if err := c.load(); err != nil {
			Log(LOG_INFO, "Warning: the new certificate cannot be used yet, the previous one is kept: "+err.Error())
		} else {
			Log(LOG_INFO, "The certificate has been replaced. It is valid until "+c.current.Leaf.NotAfter.Format("2006-01-02")+".")
		}
	}
	c.warnExpiry(now)
}

func (c *certificateFiles) warnExpiry(now time.Time) {
	if c.current.Leaf.NotAfter.Sub(now) < certificateWarning && now.Sub(c.warned) > 24*time.Hour {
		c.warned = now
		Log(LOG_INFO, "Warning: the certificate expires on "+c.current.Leaf.NotAfter.Format("2006-01-02")+".")
	}
}

func (c *certificateFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.refresh(time.Now())
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current, nil
}
