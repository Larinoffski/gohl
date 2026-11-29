package main

import (
	"context"
	"net"
	"net/url"
	"sync"
	"testing"
)

// pgProxy is a TCP proxy between the service and the compose PostgreSQL that a test
// uses to make the database unavailable without controlling Docker:
//   - Refuse closes the listener and every connection: new connections are refused;
//     Accept listens again on the same address.
//   - Pause stops forwarding bytes on every connection, old and new, without closing
//     anything: a hung network or a frozen database. Resume forwards again, including
//     the bytes held meanwhile.
//   - Sever closes every open connection, as a network partition that heals does.
type pgProxy struct {
	target, addr string

	mu    sync.Mutex
	ln    net.Listener
	conns map[net.Conn]struct{}
	gate  chan struct{} // closed while forwarding
}

func newPGProxy(t *testing.T, target string) *pgProxy {
	t.Helper()
	ln, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{target: target, addr: ln.Addr().String(), ln: ln, conns: map[net.Conn]struct{}{}, gate: make(chan struct{})}
	close(p.gate)
	go p.serve(ln)
	t.Cleanup(func() {
		p.Resume()
		p.Refuse()
	})
	return p
}

// proxiedURL is the test DATABASE_URL routed through a new proxy.
func proxiedURL(t *testing.T, databaseURL string) (string, *pgProxy) {
	t.Helper()
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	p := newPGProxy(t, u.Host)
	u.Host = p.addr
	return u.String(), p
}

func (p *pgProxy) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handle(c)
	}
}

func (p *pgProxy) handle(client net.Conn) {
	upstream, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	p.mu.Lock()
	p.conns[client], p.conns[upstream] = struct{}{}, struct{}{}
	p.mu.Unlock()
	go p.pipe(upstream, client)
	go p.pipe(client, upstream)
}

// pipe copies src to dst, waiting at the gate before every write.
func (p *pgProxy) pipe(dst, src net.Conn) {
	defer p.drop(dst, src)
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			p.mu.Lock()
			gate := p.gate
			p.mu.Unlock()
			<-gate
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *pgProxy) drop(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
		delete(p.conns, c)
	}
}

// Sever closes every open connection.
func (p *pgProxy) Sever() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		_ = c.Close()
		delete(p.conns, c)
	}
}

// Refuse closes the listener and every connection.
func (p *pgProxy) Refuse() {
	p.mu.Lock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	p.mu.Unlock()
	p.Sever()
}

// Accept listens again on the address of the proxy.
func (p *pgProxy) Accept(t *testing.T) {
	t.Helper()
	ln, err := listen(p.addr)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.ln = ln
	p.mu.Unlock()
	go p.serve(ln)
}

// Pause stops forwarding.
func (p *pgProxy) Pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.gate:
		p.gate = make(chan struct{})
	default:
	}
}

// Resume forwards again.
func (p *pgProxy) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.gate:
	default:
		close(p.gate)
	}
}
