// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
)

// openMutedCache returns a cached instance that must load and whose Redis never
// replies. loading closes when the first load reaches Redis.
func openMutedCache(t *testing.T, readTimeout time.Duration) (ac *AhoCorasick, proxy *faultProxy, loading chan struct{}) {
	t.Helper()
	proxy = newFaultProxy(t, miniredis.RunT(t).Addr())
	ac = openFaultTest(t, AhoCorasickArgs{EnableCache: true, ReadTimeout: readTimeout, MaxRetries: -1}, proxy.addr)
	if _, err := ac.Add("old"); err != nil {
		t.Fatal(err)
	}
	loading = make(chan struct{})
	var once sync.Once
	hook := func(req []byte) bool {
		if isCommand(req, "hmget") {
			once.Do(func() { close(loading) })
		}
		return false
	}
	proxy.onRequest.Store(&hook)
	proxy.mute.Store(true)
	return ac, proxy, loading
}

func TestCacheLoadWaitHonorsDeadline(t *testing.T) {
	ac, _, loading := openMutedCache(t, 2*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { _, _ = ac.Find("old") })
	<-loading

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ac.FindContext(ctx, "old"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("a 50ms deadline returned after %v", took)
	}
}

func TestCacheLoadFailureIsShared(t *testing.T) {
	const readTimeout = 200 * time.Millisecond
	ac, proxy, _ := openMutedCache(t, readTimeout)
	start := time.Now()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := ac.Find("old"); err == nil {
				t.Error("a read without Redis must fail")
			}
		})
	}
	wg.Wait()
	// One timeout each, one after another, would take 4s.
	if took := time.Since(start); took > 5*readTimeout {
		t.Fatalf("20 readers took %v to fail", took)
	}

	proxy.mute.Store(false)
	requireEventually(t, "reads to recover", func() bool {
		got, err := ac.Find("old")
		return err == nil && len(got) == 1
	})
}

// A reader that runs out of time must not fail the readers that wait for its load.
func TestCacheLoadTimeoutIsNotShared(t *testing.T) {
	proxy := newFaultProxy(t, miniredis.RunT(t).Addr())
	ac := openFaultTest(t, AhoCorasickArgs{EnableCache: true, MaxRetries: -1}, proxy.addr)
	if _, err := ac.Add("old"); err != nil {
		t.Fatal(err)
	}
	// Hold only the first load. The next one uses another connection.
	loading, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var held atomic.Bool
	hook := func(req []byte) bool {
		if isCommand(req, "hmget") && held.CompareAndSwap(false, true) {
			close(loading)
			<-release
		}
		return false
	}
	proxy.onRequest.Store(&hook)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := ac.FindContext(ctx, "old"); err == nil {
			t.Error("the held load must fail")
		}
	})
	<-loading
	for range 5 {
		wg.Go(func() {
			if got, err := ac.Find("old"); err != nil || len(got) != 1 {
				t.Errorf("waiting reader = (%v, %v)", got, err)
			}
		})
	}
	wg.Wait()
}
