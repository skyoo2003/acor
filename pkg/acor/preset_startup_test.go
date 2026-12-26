// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"slices"
	"sync/atomic"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
)

// A peer that writes while a Preset instance starts must not be missed: the new
// instance is not subscribed yet, and Redis does not repeat the invalidation.
func TestPresetStartupSeesConcurrentWrite(t *testing.T) {
	addr := miniredis.RunT(t).Addr()
	peer := openFaultTest(t, AhoCorasickArgs{}, addr)
	if _, err := peer.Add("old"); err != nil {
		t.Fatal(err)
	}
	proxy := newFaultProxy(t, addr)
	var wrote atomic.Bool
	hook := func(req []byte) bool {
		if isCommand(req, "subscribe") && wrote.CompareAndSwap(false, true) {
			if _, err := peer.Add("new"); err != nil {
				t.Error(err)
			}
		}
		return false
	}
	proxy.onRequest.Store(&hook)

	ac := openFaultTest(t, AhoCorasickArgs{Preset: PresetBalanced}, proxy.addr)
	if !wrote.Load() {
		t.Fatal("the peer never wrote")
	}
	got, err := ac.Find("old new")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"new", "old"}) {
		t.Fatalf("found %v, want [new old]", got)
	}
}
