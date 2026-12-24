// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// faultProxy sits between a client and Redis so a test can break the connection
// itself. A go-redis hook cannot: it runs outside the client's own retries, which
// is where a resent command goes wrong.
type faultProxy struct {
	addr    string
	backend string
	// onRequest sees each request before it is forwarded. It may block to hold the
	// request, and returns true to cut the connection instead of relaying the reply.
	onRequest atomic.Pointer[func(req []byte) bool]
	// mute swallows every reply and leaves the connection open.
	mute atomic.Bool

	mu     sync.Mutex
	refuse bool
	conns  map[net.Conn]struct{}
}

func newFaultProxy(t *testing.T, backend string) *faultProxy {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &faultProxy{addr: ln.Addr().String(), backend: backend, conns: make(map[net.Conn]struct{})}
	t.Cleanup(func() {
		_ = ln.Close()
		p.setRefuse(true)
	})
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(client)
		}
	}()
	return p
}

// setRefuse(true) cuts every connection and rejects new ones.
func (p *faultProxy) setRefuse(refuse bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = refuse
	if refuse {
		for conn := range p.conns {
			_ = conn.Close()
		}
	}
}

func (p *faultProxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refuse {
		return false
	}
	for _, conn := range conns {
		p.conns[conn] = struct{}{}
	}
	return true
}

func (p *faultProxy) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := new(net.Dialer).DialContext(context.Background(), "tcp", p.backend)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	if !p.track(client, server) {
		return
	}

	var cut atomic.Bool
	go func() {
		defer func() { _ = client.Close() }()
		buf := make([]byte, 64<<10)
		for {
			n, err := server.Read(buf)
			if err != nil || cut.Load() {
				return
			}
			if p.mute.Load() {
				continue
			}
			if _, err := client.Write(buf[:n]); err != nil {
				return
			}
		}
	}()

	buf := make([]byte, 64<<10)
	for {
		n, err := client.Read(buf)
		if err != nil {
			return
		}
		if hook := p.onRequest.Load(); hook != nil && (*hook)(buf[:n]) {
			cut.Store(true)
		}
		if _, err := server.Write(buf[:n]); err != nil {
			return
		}
	}
}

// loseNextReply forwards the next request naming command and drops its reply.
func (p *faultProxy) loseNextReply(command string) {
	var done atomic.Bool
	hook := func(req []byte) bool {
		return isCommand(req, command) && done.CompareAndSwap(false, true)
	}
	p.onRequest.Store(&hook)
}

// isCommand matches the RESP frame go-redis writes for a command name.
func isCommand(req []byte, name string) bool {
	return bytes.Contains(req, []byte("\r\n"+name+"\r\n"))
}

func requireEventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	if !eventually(t, 5*time.Second, ok) {
		t.Fatalf("timed out waiting for %s", what)
	}
}
