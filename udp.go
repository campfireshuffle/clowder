package main

import (
	"context"
	"log"
	"net"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
)

// udpIdle is how long a UDP flow lives without a packet from the far side.
const udpIdle = 2 * time.Minute

// onUDP serves this machine's UDP shares: each flow from a member gets its own
// socket to the target.
func (d *daemon) onUDP(port uint16) func(tailcat.ConnPacketConn) {
	for _, sh := range d.state().Shares {
		if sh.Port != port || sh.Proto != "udp" {
			continue
		}
		target := sh.Target
		return func(c tailcat.ConnPacketConn) {
			defer c.Close()
			if _, ok := d.caller(c); !ok {
				return
			}
			_, addr, err := parseUDPTarget(target)
			if err != nil {
				return
			}
			t, err := net.Dial("udp", addr)
			if err != nil {
				log.Printf("share on port %d: %v", port, err)
				return
			}
			defer t.Close()
			go copyDatagrams(c, t, func(b []byte) { c.Write(b) })
			copyDatagrams(t, c, func(b []byte) { t.Write(b) })
		}
	}
	return nil
}

// copyDatagrams reads datagrams from src and hands each to write until src
// fails or stays quiet for udpIdle, then closes other.
func copyDatagrams(other, src net.Conn, write func([]byte)) {
	defer other.Close()
	buf := make([]byte, 65535)
	for {
		src.SetReadDeadline(time.Now().Add(udpIdle))
		n, err := src.Read(buf)
		if err != nil {
			return
		}
		write(buf[:n])
	}
}

// serveUDPConnect carries each local sender's datagrams over its own flow to
// the share.
func (d *daemon) serveUDPConnect(c Connect, pc net.PacketConn) {
	var mu sync.Mutex
	flows := map[string]net.Conn{}
	defer func() {
		mu.Lock()
		for _, f := range flows {
			f.Close()
		}
		mu.Unlock()
	}()
	buf := make([]byte, 65535)
	for {
		n, src, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		mu.Lock()
		f := flows[src.String()]
		mu.Unlock()
		if f == nil {
			if f = d.dialUDP(c); f == nil {
				continue
			}
			mu.Lock()
			flows[src.String()] = f
			mu.Unlock()
			go func() {
				copyDatagrams(f, f, func(b []byte) { pc.WriteTo(b, src) })
				mu.Lock()
				delete(flows, src.String())
				mu.Unlock()
			}()
		}
		f.Write(buf[:n])
	}
}

func (d *daemon) dialUDP(c Connect) net.Conn {
	st := d.state()
	m := st.Members[c.Peer]
	if m == nil {
		return nil
	}
	port, ok := m.Shares[c.Share]
	d.mu.Lock()
	p := d.peers[c.Peer]
	d.mu.Unlock()
	if !ok || p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	f, err := p.client.DialUDPPort(ctx, port)
	if err != nil {
		log.Printf("connect %s/%s: %v", m.Name, c.Share, err)
		return nil
	}
	return f
}
