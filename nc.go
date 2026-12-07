package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ncPath is the daemon's local socket for clowder nc. It sits in the 0700
// config directory, so only this user reaches it.
func ncPath() string { return filepath.Join(homeDir(), "nc.sock") }

// serveNC lets clowder nc reach a peer's share through the daemon's tunnel.
// A client sends "<machine ID> <share>\n" and gets "ok\n" or an error line,
// then the connection carries the stream.
func (d *daemon) serveNC() {
	os.Remove(ncPath())
	ln, err := net.Listen("unix", ncPath())
	if err != nil {
		log.Printf("nc socket: %v", err)
		return
	}
	os.Chmod(ncPath(), 0o600)
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go d.handleNC(c.(*net.UnixConn))
	}
}

func (d *daemon) handleNC(c *net.UnixConn) {
	r := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := r.ReadString('\n')
	c.SetReadDeadline(time.Time{})
	if err != nil {
		c.Close()
		return
	}
	id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
	st := d.state()
	m := st.Members[id]
	d.mu.Lock()
	p := d.peers[id]
	d.mu.Unlock()
	fail := func(msg string) {
		fmt.Fprintln(c, msg)
		c.Close()
	}
	if m == nil || m.Removed || p == nil {
		fail("that machine isn't reachable yet; see clowder ls")
		return
	}
	port, ok := m.Shares[name]
	if !ok || m.UDP[name] {
		fail(fmt.Sprintf("%s has no TCP share %q", m.Name, name))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	remote, err := p.client.DialTCPPort(ctx, port)
	if err != nil {
		fail(fmt.Sprintf("couldn't reach %s/%s: %v", m.Name, name, err))
		return
	}
	fmt.Fprintln(c, "ok")
	pipe(&bufConn{c, r}, remote)
}

// bufConn reads through r, which may hold bytes already read from c.
type bufConn struct {
	*net.UnixConn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// nc connects stdin and stdout to a TCP share, for ssh's ProxyCommand.
func nc(ref string) error {
	machine, name, err := splitRef(ref)
	if err != nil {
		return err
	}
	st, err := read()
	if err != nil {
		return err
	}
	id, err := st.find(machine)
	if err != nil {
		return err
	}
	if _, ok := st.Members[id].Shares[name]; !ok {
		return fmt.Errorf("%s doesn't share %q; see clowder ls", machine, name)
	}
	if err := startIfNeeded(); err != nil {
		return err
	}
	var c net.Conn
	for range 20 { // a daemon that just started opens its socket shortly
		if c, err = net.Dial("unix", ncPath()); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("couldn't reach the clowder service: %v", err)
	}
	defer c.Close()
	fmt.Fprintf(c, "%s %s\n", id, name)
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if err != nil {
		return errors.New("the clowder service closed the connection")
	}
	if line != "ok\n" {
		return errors.New(strings.TrimSpace(line))
	}
	go func() {
		io.Copy(c, os.Stdin)
		c.(*net.UnixConn).CloseWrite()
	}()
	io.Copy(os.Stdout, r)
	return nil
}

// reset stops the service and replaces this machine's identity with a new
// one in no group, once the person agrees or with yes. The name and the relay
// setting stay.
func reset(yes bool, in *ownerInput) error {
	// A state from another version can't be read, but reset still replaces
	// it; then there is nothing to list.
	name := ""
	if st, err := read(); err == nil {
		name = st.Me().Name
		var conns []string
		for _, c := range st.Connects {
			conns = append(conns, st.connName(c))
		}
		fmt.Fprintf(out, "This forgets %s's identity, %s and %s.\n", name,
			listed(count(len(st.Shares), "share"), sortedKeys(st.Shares)), listed(count(len(conns), "connection"), conns))
		if st.Self.Owner != "" {
			fmt.Fprintf(out, "The other machines still list %s until clowder remove %s runs on a machine with the owner key.\n", name, name)
		}
	}
	if !yes && !in.confirm("Reset this machine?") {
		return errors.New("nothing was reset")
	}
	// down returns once no daemon holds this home's lock, so none can
	// write the old identity back.
	if err := down(); err != nil {
		return err
	}
	// Hold the daemon lock while the identity changes, so no daemon runs
	// on the old one or starts in between.
	daemonLock, err := lockDaemon()
	if err != nil {
		return fmt.Errorf("clowder is still running, so the identity was kept: %w", err)
	}
	defer daemonLock.Close()
	lock, err := os.OpenFile(filepath.Join(homeDir(), "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var old struct {
		Relay string `json:"relay"`
	}
	if b, err := os.ReadFile(statePath()); err == nil {
		json.Unmarshal(b, &old)
	}
	st := newState(name)
	st.Relay = old.Relay
	if err := st.save(); err != nil {
		return err
	}
	os.Remove(ncPath())
	fmt.Fprintf(out, "Reset %s. It has a new identity and is in no group; join one with clowder join <code>.\n", st.Me().Name)
	return nil
}

// listed is "2 shares (web, ssh)", or just "0 shares".
func listed(counted string, names []string) string {
	if len(names) == 0 {
		return counted
	}
	return counted + " (" + strings.Join(names, ", ") + ")"
}
