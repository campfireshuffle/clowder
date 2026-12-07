package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

const (
	reloadEvery = 2 * time.Second
	syncEvery   = 15 * time.Second
	callTimeout = 30 * time.Second
)

// Status is what the daemon reports about itself and its peers, for clowder ls.
type Status struct {
	PID       int                    `json:"pid"`
	Heartbeat time.Time              `json:"heartbeat"`
	Peers     map[string]*PeerStatus `json:"peers"`
	// StateMod is the modification time of the state.json whose connections
	// Connects reflects. clowder connect waits for it to reach its own write.
	StateMod time.Time       `json:"stateMod,omitzero"`
	Connects []ConnectStatus `json:"connects,omitempty"`
}

// ConnectStatus reports one wanted connection: listening on 127.0.0.1:Port
// when Error is empty, otherwise why the daemon couldn't listen. The daemon
// keeps retrying a connection that failed.
type ConnectStatus struct {
	Connect
	Error string `json:"error,omitempty"`
}

// connStatus finds c in the status, if the daemon reported it.
func (s *Status) connStatus(c Connect) (ConnectStatus, bool) {
	for _, cs := range s.Connects {
		if cs.Connect == c {
			return cs, true
		}
	}
	return ConnectStatus{}, false
}

type PeerStatus struct {
	Seen  time.Time `json:"seen,omitzero"`
	Path  string    `json:"path,omitempty"`
	Error string    `json:"error,omitempty"`
}

type peer struct {
	addr   tailcat.Addr
	client *tailcat.Client
}

type daemon struct {
	srv  *tailcat.Server
	logf logger.Logf

	mu        sync.Mutex
	st        *State
	peers     map[string]*peer
	listeners map[Connect]net.Listener
	udpConns  map[Connect]net.PacketConn
	status    map[string]*PeerStatus

	// wantConn holds the connections in the state last reconciled, with the
	// error of the last failed bind ("" once listening), and stateMod that
	// state's modification time. Both are replaced on every reconcile.
	wantConn map[Connect]string
	stateMod time.Time
	retrying bool

	// Tests replace these; nil means the tailcat server's methods.
	peerKey    func(net.Addr) (key.NodePublic, bool)
	disconnect func(key.NodePublic)
}

func tailcatLogf() logger.Logf {
	if os.Getenv("CLOWDER_VERBOSE") != "" {
		return log.Printf
	}
	return logger.Discard
}

func runDaemon() error {
	lock, err := lockDaemon()
	if err != nil {
		return err
	}
	defer lock.Close()
	st, err := read()
	if err != nil {
		return err
	}
	region, err := relayRegion(st)
	if err != nil {
		return fmt.Errorf("finding a relay: %w", err)
	}
	d := &daemon{
		logf:      tailcatLogf(),
		st:        st,
		peers:     map[string]*peer{},
		listeners: map[Connect]net.Listener{},
		udpConns:  map[Connect]net.PacketConn{},
		status:    map[string]*PeerStatus{},
	}
	d.srv = &tailcat.Server{
		Key:          st.Self.ServerKey,
		PresharedKey: st.Self.PSK,
		Region:       region,
		Logf:         d.logf,
		AllowClient:  d.allow,
		OnTCP:        d.onTCP,
		OnUDP:        d.onUDP,
	}
	if err := d.srv.Start(); err != nil {
		return fmt.Errorf("starting the tunnel: %w", err)
	}
	defer d.srv.Close()
	go d.serveNC()

	addr := d.srv.TailcatAddr()
	st, err = update(func(s *State) error {
		s.Self.RegionID = int(region.RegionID)
		if s.Me().Addr != addr {
			s.Me().Addr = addr
			s.touch()
		}
		return nil
	})
	if err != nil {
		return err
	}
	log.Printf("clowder is up as %s", st.Me().Name)

	var lastMod time.Time
	var lastSync time.Time
	var lastCards string
	for {
		if fi, err := os.Stat(statePath()); err == nil && !fi.ModTime().Equal(lastMod) {
			lastMod = fi.ModTime()
			st, err := loadState()
			if err != nil {
				log.Printf("reading state: %v", err)
			} else {
				d.reconcile(st)
				// Sync now if any card changed, so news spreads quickly.
				if cards := cardsFingerprint(st); cards != lastCards {
					lastCards = cards
					lastSync = time.Time{}
				}
			}
		}
		if time.Since(lastSync) > syncEvery {
			lastSync = time.Now()
			go d.syncAll()
		}
		d.writeStatus()
		time.Sleep(reloadEvery)
	}
}

// relayRegion returns the region of the relay map this machine's address
// names. It keeps the saved region while the map still has it, so the address
// stays the same across restarts, and otherwise picks the nearest one. The
// saved ID is always the map's own, never one tailcat.ParseAddr made up.
func relayRegion(st *State) (*tailcfg.DERPRegion, error) {
	opts := []any{tailcat.ExpandForServer}
	if st.Relay != "" {
		opts = append(opts, tailcat.DERPMapURL(st.Relay))
	}
	ci := tailcat.ConnInfo{RegionID: tailcfg.DERPRegionID(st.Self.RegionID)}
	if ci.RegionID == 0 || ci.Expand(context.Background(), opts...) != nil {
		ci = tailcat.ConnInfo{RegionID: -1}
		if err := ci.Expand(context.Background(), opts...); err != nil {
			return nil, err
		}
	}
	if r := ci.Region[0]; r.RegionID != 0 {
		return r, nil
	}
	return nil, errors.New("the relay map names a region without an ID")
}

func cardsFingerprint(st *State) string {
	b, _ := json.Marshal(st.Members)
	return string(b)
}

func (d *daemon) state() *State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

// allow admits a client only if its key is on a current member's card.
func (d *daemon) allow(k key.NodePublic) bool {
	st := d.state()
	if st.Me().Removed {
		return false
	}
	_, ok := st.owner(k)
	return ok
}

// adopt makes st the state AllowClient and the share handlers see, as soon as
// a merge decides it, so a removal takes effect before state.json shows it.
func (d *daemon) adopt(st *State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.adoptLocked(st)
}

// adoptLocked keeps every card and removal the current view holds, so a
// state read from disk before a merge never brings back what it replaced.
func (d *daemon) adoptLocked(st *State) {
	if d.st != nil {
		st.mergeMsg(d.st.msg())
	}
	d.st = st
}

func (d *daemon) onTCP(port uint16) func(net.Conn) {
	if port == controlPort {
		return d.handleControl
	}
	for _, sh := range d.state().Shares {
		if sh.Port == port && sh.Proto != "udp" {
			target := sh.Target
			return func(c net.Conn) {
				if _, ok := d.caller(c); !ok {
					c.Close()
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
				defer cancel()
				t, err := dialTarget(ctx, target)
				if err != nil {
					log.Printf("share on port %d: %v", port, err)
					c.Close()
					return
				}
				pipe(c, t)
			}
		}
	}
	return nil
}

// caller returns the ID of the member on the other end of c. A member removed
// after it connected is refused here even though its tunnel is still up.
func (d *daemon) caller(c net.Conn) (string, bool) {
	peerKey := d.peerKey
	if peerKey == nil {
		peerKey = d.srv.PeerKey
	}
	k, ok := peerKey(c.RemoteAddr())
	if !ok {
		return "", false
	}
	return d.state().owner(k)
}

func (d *daemon) handleControl(c net.Conn) {
	id, ok := d.caller(c)
	if !ok {
		c.Close()
		return
	}
	answer(c, callTimeout, func(msg message) message {
		if msg.Version < protocolVersion {
			return message{Version: protocolVersion, Error: "this machine needs a newer clowder"}
		}
		st, err := update(func(s *State) error {
			s.mergeMsg(msg)
			return nil
		})
		if err != nil {
			return message{Version: protocolVersion, Error: err.Error()}
		}
		// Not inside update: reconcile takes the state lock under d.mu.
		d.adopt(st)
		d.markSeen(id, "")
		return st.msg()
	})
}

// reconcile brings clients, revocations and local listeners in line with st.
func (d *daemon) reconcile(st *State) {
	// Give every peer a client key before dialing it.
	for _, id := range st.peers() {
		if _, ok := st.Self.PeerKeys[id]; !ok {
			if s, err := update(func(s *State) error {
				_, err := s.clientKeyFor(id)
				return err
			}); err == nil {
				st = s
			} else {
				log.Printf("%s: %v", st.Members[id].Name, err)
			}
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.adoptLocked(st)

	want := map[string]bool{}
	if !st.Me().Removed {
		for _, id := range st.peers() {
			want[id] = true
		}
	}
	for id, p := range d.peers {
		if !want[id] || p.addr != st.Members[id].Addr {
			p.client.Close()
			delete(d.peers, id)
		}
	}
	for id := range want {
		m := st.Members[id]
		k, ok := st.Self.PeerKeys[id]
		if _, have := d.peers[id]; have || !ok || m.Addr == "" {
			continue
		}
		d.peers[id] = &peer{addr: m.Addr, client: &tailcat.Client{
			Server:     m.Addr,
			Key:        k,
			Logf:       d.logf,
			DERPMapURL: st.Relay,
		}}
	}

	// Drop the tunnels of removed members. AllowClient already refuses them.
	for id, m := range st.Members {
		if m.Removed && id != st.ID() {
			for _, k := range m.ClientKeys {
				if d.disconnect != nil {
					d.disconnect(k)
				} else {
					d.srv.DisconnectClient(k)
				}
			}
			delete(d.status, id)
		}
	}

	// Read the connections with the file's modification time under the state
	// lock, so the time matches the content and clowder connect can wait for
	// the outcome of its own write.
	if cur, mod, err := stampedState(); err != nil {
		log.Printf("reading state: %v", err)
	} else {
		d.stateMod = mod.UTC()
		prev := d.wantConn
		d.wantConn = map[Connect]string{}
		for _, c := range cur.Connects {
			if m := cur.Members[c.Peer]; m != nil && !m.Removed {
				d.wantConn[c] = prev[c]
			}
		}
	}
	for c, ln := range d.listeners {
		if _, ok := d.wantConn[c]; !ok {
			ln.Close()
			delete(d.listeners, c)
		}
	}
	for c, pc := range d.udpConns {
		if _, ok := d.wantConn[c]; !ok {
			pc.Close()
			delete(d.udpConns, c)
		}
	}
	if d.bindListeners() && !d.retrying {
		d.retrying = true
		go d.retryListeners()
	}
}

// bindListeners listens for every wanted connection that has no listener and
// reports whether any still failed. A failure is logged only when its reason
// changes, so a reload doesn't repeat it. Call with d.mu held.
func (d *daemon) bindListeners() (failed bool) {
	for c, lastErr := range d.wantConn {
		if _, ok := d.listeners[c]; ok {
			continue
		}
		if _, ok := d.udpConns[c]; ok {
			continue
		}
		var ln net.Listener
		var err error
		var local net.Addr
		if m := d.st.Members[c.Peer]; m != nil && m.UDP[c.Share] {
			var pc net.PacketConn
			if pc, err = net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(c.Port))); err == nil {
				local = pc.LocalAddr()
				d.udpConns[c] = pc
				go d.serveUDPConnect(c, pc)
			}
		} else if ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(c.Port))); err == nil {
			local = ln.Addr()
			d.listeners[c] = ln
			go d.serveConnect(c, ln)
		}
		if err != nil {
			if err.Error() != lastErr {
				log.Printf("connect %s: %v", d.connName(c), err)
			}
			d.wantConn[c] = err.Error()
			failed = true
			continue
		}
		if lastErr != "" {
			log.Printf("connect %s: listening on %s", d.connName(c), local)
		}
		d.wantConn[c] = ""
	}
	return failed
}

func (d *daemon) connName(c Connect) string {
	if m := d.st.Members[c.Peer]; m != nil {
		return m.Name + "/" + c.Share
	}
	return c.Peer + "/" + c.Share
}

// retryListeners retries failed binds until every wanted connection listens.
func (d *daemon) retryListeners() {
	for {
		time.Sleep(reloadEvery)
		d.mu.Lock()
		if !d.bindListeners() {
			d.retrying = false
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
	}
}

// stampedState loads the state and its modification time under the state
// lock, so that no writer can change one between reading the other.
func stampedState() (*State, time.Time, error) {
	lock, err := os.OpenFile(filepath.Join(homeDir(), "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, time.Time{}, err
	}
	fi, err := os.Stat(statePath())
	if err != nil {
		return nil, time.Time{}, err
	}
	st, err := loadState()
	return st, fi.ModTime(), err
}

func (d *daemon) serveConnect(c Connect, ln net.Listener) {
	for {
		local, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			st := d.state()
			m := st.Members[c.Peer]
			if m == nil {
				local.Close()
				return
			}
			port, ok := m.Shares[c.Share]
			d.mu.Lock()
			p := d.peers[c.Peer]
			d.mu.Unlock()
			if !ok || p == nil {
				local.Close()
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
			defer cancel()
			remote, err := p.client.DialTCPPort(ctx, port)
			if err != nil {
				log.Printf("connect %s/%s: %v", m.Name, c.Share, err)
				local.Close()
				return
			}
			pipe(local, remote)
		}()
	}
}

// syncAll swaps cards with every peer.
func (d *daemon) syncAll() {
	d.mu.Lock()
	peers := map[string]*peer{}
	for id, p := range d.peers {
		peers[id] = p
	}
	d.mu.Unlock()

	var wg sync.WaitGroup
	for id, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.markSeen(id, d.syncOne(p))
		}()
	}
	wg.Wait()
}

func (d *daemon) syncOne(p *peer) string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	// A peer that restarted has forgotten us, and tailcat's client only
	// introduces itself on first use. Ping repeats the introduction.
	if _, err := p.client.Ping(ctx); err != nil {
		return err.Error()
	}
	c, err := p.client.DialTCPPort(ctx, controlPort)
	if err != nil {
		return err.Error()
	}
	defer c.Close()
	st := d.state()
	reply, err := exchange(c, st.msg(), callTimeout)
	if err != nil {
		return err.Error()
	}
	st, err = update(func(s *State) error {
		s.mergeMsg(reply)
		return nil
	})
	if err != nil {
		return err.Error()
	}
	d.adopt(st)
	return ""
}

func (d *daemon) markSeen(id, errText string) {
	path := ""
	if errText == "" {
		d.mu.Lock()
		p := d.peers[id]
		d.mu.Unlock()
		if p != nil {
			path = pathOf(p.client)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ps := d.status[id]
	if ps == nil {
		ps = &PeerStatus{}
		d.status[id] = ps
	}
	ps.Error = errText
	if errText == "" {
		ps.Seen = time.Now().UTC()
		if path != "" {
			ps.Path = path
		}
	}
}

// pathOf reports whether the tunnel to a peer is direct or relayed.
func pathOf(c *tailcat.Client) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := c.DiscoPing(ctx)
	switch {
	case err != nil:
		return ""
	case res.Endpoint != "":
		return "direct"
	case res.DERPRegionCode != "":
		return "relay " + res.DERPRegionCode
	default:
		return "relay"
	}
}

func (d *daemon) writeStatus() {
	d.mu.Lock()
	s := Status{PID: os.Getpid(), Heartbeat: time.Now().UTC(), Peers: d.status, StateMod: d.stateMod}
	for c, errText := range d.wantConn {
		s.Connects = append(s.Connects, ConnectStatus{Connect: c, Error: errText})
	}
	sort.Slice(s.Connects, func(i, j int) bool { return s.Connects[i].Port < s.Connects[j].Port })
	b, err := json.MarshalIndent(s, "", "  ")
	d.mu.Unlock()
	if err != nil {
		return
	}
	tmp := statusPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, statusPath())
	}
}

func readStatus() (*Status, error) {
	b, err := os.ReadFile(statusPath())
	if err != nil {
		return nil, err
	}
	s := new(Status)
	return s, json.Unmarshal(b, s)
}

func lockPath() string { return filepath.Join(homeDir(), "daemon.lock") }

// lockDaemon takes this home's daemon lock, so that at most one daemon runs
// per CLOWDER_HOME. The lock is a POSIX record lock on daemon.lock: the kernel
// releases it when the daemon exits for any reason, including a crash, and
// other processes can ask who holds it without taking it. The file itself is
// created on the first start and never removed; it holds no data.
func lockDaemon() (*os.File, error) {
	f, err := os.OpenFile(lockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		f.Close()
		if pid := daemonPID(); pid != 0 {
			return nil, fmt.Errorf("clowder is already running (pid %d)", pid)
		}
		return nil, fmt.Errorf("locking %s: %w", lockPath(), err)
	}
	return f, nil
}

// daemonPID returns the PID of the daemon that holds this home's lock, or 0
// if none does.
func daemonPID() int {
	f, err := os.OpenFile(lockPath(), os.O_RDWR, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil || lk.Type == syscall.F_UNLCK {
		return 0
	}
	return int(lk.Pid)
}

// running reports whether a daemon runs for this home.
func running() bool { return daemonPID() != 0 }
