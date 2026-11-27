package consul

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Integration: set F2C_TEST_CONSUL to run against a real Consul.
func TestReadWriteLock(t *testing.T) {
	c := NewClient(integrationURI(t), "")
	dir := "f2ctest/locks/" + time.Now().Format("150405.000") + "/"

	r1, err := c.AcquireLock(dir, ReadLock, "reader1", 3*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := c.AcquireLock(dir, ReadLock, "reader2", 3*time.Second, nil)
	if err != nil {
		t.Fatalf("second reader should not wait: %v", err)
	}

	// A writer waits for the readers and times out while they hold it.
	var waited atomic.Bool
	_, err = c.AcquireLock(dir, WriteLock, "writer", 2*time.Second, func(h Holder) {
		waited.Store(true)
		if h.Mode != "read" {
			t.Errorf("waiting for %+v, want a reader", h)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") || !waited.Load() {
		t.Fatalf("writer with readers: err=%v waited=%v", err, waited.Load())
	}

	// Once the readers are gone, the writer gets the lock.
	r1.Release()
	r2.Release()
	w, err := c.AcquireLock(dir, WriteLock, "writer pipeline 1234", 3*time.Second, nil)
	if err != nil {
		t.Fatalf("writer after readers: %v", err)
	}

	// Readers and other writers wait for the writer and see who holds it.
	var holder Holder
	_, err = c.AcquireLock(dir, ReadLock, "reader3", 2*time.Second, func(h Holder) { holder = h })
	if err == nil || holder.Who != "writer pipeline 1234" || holder.Mode != "write" {
		t.Fatalf("reader during write: err=%v holder=%+v", err, holder)
	}
	if _, err = c.AcquireLock(dir, WriteLock, "writer2", 2*time.Second, nil); err == nil {
		t.Fatal("second writer should time out")
	}

	// A reader waiting while the writer finishes gets the lock.
	done := make(chan error, 1)
	go func() {
		r, err := c.AcquireLock(dir, ReadLock, "reader4", 10*time.Second, nil)
		if err == nil {
			r.Release()
		}
		done <- err
	}()
	time.Sleep(1500 * time.Millisecond)
	w.Release()
	if err := <-done; err != nil {
		t.Fatalf("reader after writer: %v", err)
	}

	// A crashed holder: its session disappears and the lock is free again.
	crashed, err := c.AcquireLock(dir, WriteLock, "crashed", 3*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	close(crashed.stop) // stop renewing without releasing
	crashed.wg.Wait()
	c.do("PUT", "/v1/session/destroy/"+crashed.session, nil, nil)
	w2, err := c.AcquireLock(dir, WriteLock, "after crash", 5*time.Second, nil)
	if err != nil {
		t.Fatalf("lock after crashed session: %v", err)
	}
	w2.Release()
	w2.Release() // idempotent
}
