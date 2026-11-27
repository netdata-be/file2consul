package consul

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// LockMode is the kind of lock: many readers, or one writer.
type LockMode int

const (
	ReadLock  LockMode = iota // shared: dry runs
	WriteLock                 // exclusive: runs that write
)

func (m LockMode) String() string {
	if m == WriteLock {
		return "write"
	}
	return "read"
}

// sessionTTL is the session lifetime; it is renewed every TTL/3 while
// the lock is held. When a run dies, Consul deletes its lock keys after
// the TTL (session behavior "delete").
const sessionTTL = 30 * time.Second

// Lock is a readers-writer lock in Consul for one directory:
//
//	<dir>write          held (acquire=session) by the single writer
//	<dir>read/<session> one key per reader, held by that reader's session
//
// Readers and writers first announce themselves and then check for the
// other side, so they can never both proceed: a reader that sees a
// writer withdraws, a writer waits until all readers are gone. Waiting
// writers take precedence over new readers.
type Lock struct {
	c       *Client
	dir     string
	mode    LockMode
	session string
	key     string // our lock key
	stop    chan struct{}
	wg      sync.WaitGroup
}

// Holder describes who holds a lock; it is stored as the lock key value.
type Holder struct {
	Mode  string `json:"mode"`
	Since string `json:"since"`
	Who   string `json:"who,omitempty"`
}

// AcquireLock takes a read or write lock on dir (ending in "/"), waiting
// up to timeout. who describes this run (user, pipeline) for others that
// have to wait. waiting is called once with the current holder when the
// lock is not free immediately.
func (c *Client) AcquireLock(dir string, mode LockMode, who string, timeout time.Duration, waiting func(Holder)) (*Lock, error) {
	sid, err := c.createSession("file2consul " + mode.String() + " lock " + dir)
	if err != nil {
		return nil, err
	}
	l := &Lock{c: c, dir: dir, mode: mode, session: sid, stop: make(chan struct{})}
	l.wg.Add(1)
	go l.renew()

	holder, _ := json.Marshal(Holder{Mode: mode.String(), Since: time.Now().UTC().Format(time.RFC3339), Who: who})
	deadline := time.Now().Add(timeout)
	notified := false
	wait := func(h Holder) error {
		if !notified && waiting != nil {
			waiting(h)
			notified = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for the %s lock on %s (held: %s %s since %s)", timeout, mode, dir, h.Mode, h.Who, h.Since)
		}
		time.Sleep(time.Second)
		return nil
	}

	for {
		var err error
		var busy *Holder
		if mode == WriteLock {
			busy, err = l.tryWrite(holder)
		} else {
			busy, err = l.tryRead(holder)
		}
		if err != nil {
			l.Release()
			return nil, err
		}
		if busy == nil {
			return l, nil
		}
		if err := wait(*busy); err != nil {
			l.Release()
			return nil, err
		}
	}
}

// tryWrite returns nil when the write lock is held and no readers are
// left, otherwise the holder we are waiting for.
func (l *Lock) tryWrite(holder []byte) (*Holder, error) {
	if l.key == "" {
		ok, err := l.c.acquire(l.dir+"write", l.session, holder)
		if err != nil {
			return nil, err
		}
		if !ok {
			return l.holderOf(l.dir + "write")
		}
		l.key = l.dir + "write"
	}
	readers, err := l.c.GetTree(l.dir + "read/")
	if err != nil {
		return nil, err
	}
	for k, e := range readers {
		if e.Session == "" { // left behind without a session: clean up
			l.c.WriteCAS([]Op{{Key: k, Delete: true, Force: true}})
			continue
		}
		return decodeHolder(e.Value), nil
	}
	return nil, nil
}

// tryRead returns nil when the read lock is held, otherwise the writer
// we are waiting for.
func (l *Lock) tryRead(holder []byte) (*Holder, error) {
	if w, err := l.holderOf(l.dir + "write"); err != nil || w != nil {
		return w, err
	}
	key := l.dir + "read/" + l.session
	ok, err := l.c.acquire(key, l.session, holder)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("could not create read lock key %s", key)
	}
	// A writer may have arrived in between: let it go first.
	if w, err := l.holderOf(l.dir + "write"); err != nil || w != nil {
		l.c.release(key, l.session)
		l.c.WriteCAS([]Op{{Key: key, Delete: true, Force: true}})
		return w, err
	}
	l.key = key
	return nil, nil
}

// holderOf returns the holder of a lock key, or nil if it is free.
func (l *Lock) holderOf(key string) (*Holder, error) {
	got, err := l.c.GetKeys([]string{key})
	if err != nil {
		return nil, err
	}
	if e, ok := got[key]; ok && e.Session != "" {
		return decodeHolder(e.Value), nil
	}
	return nil, nil
}

func decodeHolder(v string) *Holder {
	var h Holder
	if json.Unmarshal([]byte(v), &h) != nil {
		h.Who = "unknown"
	}
	return &h
}

func (l *Lock) renew() {
	defer l.wg.Done()
	t := time.NewTicker(sessionTTL / 3)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			l.c.do("PUT", "/v1/session/renew/"+l.session, nil, nil)
		}
	}
}

// Release frees the lock and ends the session. Safe to call twice.
func (l *Lock) Release() {
	if l == nil || l.stop == nil {
		return
	}
	close(l.stop)
	l.wg.Wait()
	l.stop = nil
	if l.key != "" {
		l.c.release(l.key, l.session)
		if l.mode == ReadLock {
			l.c.WriteCAS([]Op{{Key: l.key, Delete: true, Force: true}})
		}
	}
	l.c.do("PUT", "/v1/session/destroy/"+l.session, nil, nil)
}

func (c *Client) createSession(name string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"Name": name, "TTL": sessionTTL.String(), "Behavior": "delete", "LockDelay": "1s",
	})
	status, _, resp, err := c.do("PUT", "/v1/session/create", nil, body)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("creating Consul session: status=%d body=%s", status, strings.TrimSpace(string(resp)))
	}
	var out struct{ ID string }
	if err := json.Unmarshal(resp, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("creating Consul session: unexpected response %s", resp)
	}
	return out.ID, nil
}

// acquire tries to take key as a lock for session (PUT ?acquire=).
func (c *Client) acquire(key, session string, value []byte) (bool, error) {
	q := url.Values{}
	q.Set("acquire", session)
	status, _, body, err := c.do("PUT", "/v1/kv/"+escapeKeyPath(key), q, value)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("acquiring lock %s: status=%d body=%s", key, status, strings.TrimSpace(string(body)))
	}
	return strings.TrimSpace(string(body)) == "true", nil
}

func (c *Client) release(key, session string) {
	q := url.Values{}
	q.Set("release", session)
	c.do("PUT", "/v1/kv/"+escapeKeyPath(key), q, nil)
}
