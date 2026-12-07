package main

import "testing"

// A connection saved for a machine that another member has since removed must
// not crash ls, the TCP listener or the UDP dialer.
func TestConnectToRemovedPeerDoesNotPanic(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	c := Connect{Peer: "gone", Share: "web", Port: 1}
	st, err := update(func(s *State) error {
		s.Connects = append(s.Connects, c)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := list(); err != nil {
		t.Fatal(err)
	}
	d := &daemon{st: st, peers: map[string]*peer{}}
	if conn := d.dialUDP(c); conn != nil {
		t.Fatal("dialUDP returned a connection to a removed peer")
	}
}
