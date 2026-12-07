package main

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// stateVersion is the format of state.json. Version 1, which had no version
// field and unsigned cards, can't be migrated: its cards carry no signatures.
const stateVersion = 2

// Member is the part of a verified card that the rest of clowder uses, keyed
// by machine ID in State.Members. State.Members is rebuilt from the signed
// cards whenever they change; only this machine's own entry is edited, and
// touch signs it into a new card.
type Member struct {
	Name       string
	Addr       tailcat.Addr
	ClientKeys []key.NodePublic
	// Shares maps a share's name to the tunnel port it answers on.
	Shares map[string]uint16
	// UDP holds the names of shares that carry UDP rather than TCP.
	UDP     map[string]bool
	Seq     uint64
	Removed bool
}

// Self holds this machine's private keys.
type Self struct {
	// MachineKey signs this machine's card. Its public half is the ID.
	MachineKey ed25519.PrivateKey `json:"machineKey"`
	// Owner is the public half of the owner key, which signs device
	// certificates and removals. No machine holds the private half.
	// It is empty until this machine's first invite or join.
	Owner     string               `json:"owner,omitempty"`
	Cert      Signed               `json:"cert"`
	ServerKey key.NodePrivate      `json:"serverKey"`
	PSK       tailcat.PresharedKey `json:"psk"`
	RegionID  int                  `json:"regionID,omitempty"`
	// PeerKeys maps a peer's ID to the client key this machine dials it
	// with. SpareKey is announced on the card but not yet given to a peer,
	// so a peer met for the first time already knows the key it is dialed
	// with.
	PeerKeys map[string]key.NodePrivate `json:"peerKeys"`
	SpareKey key.NodePrivate            `json:"spareKey"`
}

// Share is something on this machine that the group can reach: a port, a
// host:port, or a Unix socket. Proto is tcp or udp. The target never leaves
// this machine.
type Share struct {
	Port   uint16 `json:"port"`
	Target string `json:"target"`
	Proto  string `json:"proto"`
}

// firstSharePort is the lowest tunnel port a share is given.
const firstSharePort = 10000

// Connect is a share on another machine that this machine listens for on
// 127.0.0.1.
type Connect struct {
	Peer  string `json:"peer"`
	Share string `json:"share"`
	Port  int    `json:"port"`
}

type State struct {
	Version  int               `json:"version"`
	Self     Self              `json:"self"`
	Relay    string            `json:"relay,omitempty"`
	Cards    map[string]*Card  `json:"cards"`
	Removals map[string]Signed `json:"removals,omitempty"`
	Shares   map[string]Share  `json:"shares"`
	Connects []Connect         `json:"connects,omitempty"`

	Members map[string]*Member `json:"-"`
}

func homeDir() string {
	if d := os.Getenv("CLOWDER_HOME"); d != "" {
		return d
	}
	return defaultHome(runtime.GOOS, os.Getenv)
}

// defaultHome is where clowder keeps its files without CLOWDER_HOME:
// ~/Library/Application Support/clowder on macOS, and elsewhere
// $XDG_STATE_HOME/clowder, which defaults to ~/.local/state/clowder.
func defaultHome(goos string, getenv func(string) string) string {
	if goos == "darwin" {
		return filepath.Join(getenv("HOME"), "Library", "Application Support", "clowder")
	}
	if d := getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "clowder")
	}
	return filepath.Join(getenv("HOME"), ".local", "state", "clowder")
}

func statePath() string  { return filepath.Join(homeDir(), "state.json") }
func statusPath() string { return filepath.Join(homeDir(), "status.json") }

// ID is this machine's ID in State.Members.
func (s *State) ID() string { return keyID(pubOf(s.Self.MachineKey)) }

// Me is this machine's own card.
func (s *State) Me() *Member { return s.Members[s.ID()] }

// person is the owner key's public half, or nil before there is one, which
// verifies nothing.
func (s *State) person() ed25519.PublicKey {
	pub, err := parseID(s.Self.Owner)
	if err != nil {
		return nil
	}
	return pub
}

// newState makes a new identity in no group. Its name is name, or if that's
// empty, CLOWDER_NAME or the host's name.
func newState(name string) *State {
	if name == "" {
		name = os.Getenv("CLOWDER_NAME")
	}
	if name == "" {
		hostname, _ := os.Hostname()
		name = strings.ToLower(strings.SplitN(hostname, ".", 2)[0])
	}
	if name == "" {
		name = "machine"
	}
	_, machine, _ := ed25519.GenerateKey(nil)
	st := &State{
		Version: stateVersion,
		Self: Self{
			MachineKey: machine,
			ServerKey:  key.NewNode(),
			PSK:        tailcat.NewPresharedKey(),
			PeerKeys:   map[string]key.NodePrivate{},
			SpareKey:   key.NewNode(),
		},
		Cards:    map[string]*Card{},
		Removals: map[string]Signed{},
		Shares:   map[string]Share{},
	}
	st.Members = map[string]*Member{st.ID(): {Name: name}}
	st.touch()
	return st
}

func loadState() (*State, error) {
	b, err := os.ReadFile(statePath())
	if errors.Is(err, os.ErrNotExist) {
		return newState(""), nil
	}
	if err != nil {
		return nil, err
	}
	st := new(State)
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("reading %s: %w", statePath(), err)
	}
	if st.Version != stateVersion {
		return nil, fmt.Errorf("%s is from another version of clowder; run clowder reset to start fresh, then join your group again", statePath())
	}
	if st.Cards == nil {
		st.Cards = map[string]*Card{}
	}
	if st.Removals == nil {
		st.Removals = map[string]Signed{}
	}
	if st.Shares == nil {
		st.Shares = map[string]Share{}
	}
	if st.Self.PeerKeys == nil {
		st.Self.PeerKeys = map[string]key.NodePrivate{}
	}
	st.index()
	if st.Me() == nil {
		return nil, fmt.Errorf("%s has no valid card for this machine", statePath())
	}
	return st, nil
}

// index rebuilds Members from the cards and removals that verify.
func (s *State) index() {
	person := s.person()
	s.Members = map[string]*Member{}
	for id, c := range s.Cards {
		b, err := c.verify(person)
		if id == s.ID() {
			// This machine's own card counts before it has a certificate.
			b, err = c.body()
		}
		if err != nil || b.ID != id {
			continue
		}
		m := &Member{Name: b.Name, Addr: b.Addr, ClientKeys: b.ClientKeys, Seq: b.Seq, Shares: map[string]uint16{}, UDP: map[string]bool{}}
		for name, sh := range b.Shares {
			m.Shares[name] = sh.Port
			if sh.Proto == "udp" {
				m.UDP[name] = true
			}
		}
		s.Members[id] = m
	}
	for id, r := range s.Removals {
		if got, ok := removedBy(r, person); ok && got == id {
			if m := s.Members[id]; m != nil {
				m.Removed = true
			}
		}
	}
}

func (s *State) save() error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath())
}

// update loads the state under a lock, applies fn, and saves the result if fn
// returns no error. The CLI and the daemon both change the state this way.
func update(fn func(*State) error) (*State, error) {
	if err := os.MkdirAll(homeDir(), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(homeDir(), "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	st, err := loadState()
	if err != nil {
		return nil, err
	}
	if err := fn(st); err != nil {
		return nil, err
	}
	return st, st.save()
}

// freeSharePort returns the lowest tunnel port no share uses.
func (s *State) freeSharePort() uint16 {
	used := map[uint16]bool{}
	for _, sh := range s.Shares {
		used[sh.Port] = true
	}
	p := uint16(firstSharePort)
	for used[p] {
		p++
	}
	return p
}

// read returns the current state without changing it, creating it on first
// use so that the machine's keys exist.
func read() (*State, error) { return update(func(*State) error { return nil }) }

// touch signs this machine's card again from its entry in Members and its
// shares, with the next sequence number, so that peers take the new copy.
func (s *State) touch() {
	me := s.Me()
	b := cardBody{ID: s.ID(), Seq: me.Seq + 1, Name: me.Name, Addr: me.Addr}
	me.Seq = b.Seq
	me.Shares, me.UDP = map[string]uint16{}, map[string]bool{}
	for name, sh := range s.Shares {
		if b.Shares == nil {
			b.Shares = map[string]cardShare{}
		}
		b.Shares[name] = cardShare{Port: sh.Port, Proto: sh.Proto, Access: []string{"owner"}}
		me.Shares[name] = sh.Port
		me.UDP[name] = sh.Proto == "udp"
	}
	for _, k := range s.Self.PeerKeys {
		b.ClientKeys = append(b.ClientKeys, k.Public())
	}
	b.ClientKeys = append(b.ClientKeys, s.Self.SpareKey.Public())
	slices.SortFunc(b.ClientKeys, func(x, y key.NodePublic) int { return strings.Compare(x.String(), y.String()) })
	me.ClientKeys = b.ClientKeys
	s.Cards[s.ID()] = &Card{Signed: sign(s.Self.MachineKey, "card", b), Cert: s.Self.Cert}
}

// merge folds another machine's copy of the group into s and reports whether
// anything changed. A card is taken only if its machine signed it, this
// machine's person certified that machine, and its sequence number is higher
// than the copy held. Only this machine signs its own card; others may only
// remove it, with a removal the person signed. A removal is permanent.
func (s *State) merge(cards map[string]*Card, removals map[string]Signed) bool {
	person := s.person()
	changed := false
	for id, r := range removals {
		if _, ok := s.Removals[id]; ok {
			continue
		}
		if got, ok := removedBy(r, person); ok && got == id {
			s.Removals[id] = r
			s.dropConnects(id)
			changed = true
		}
	}
	for id, c := range cards {
		if c == nil || id == s.ID() {
			continue
		}
		b, err := c.verify(person)
		if err != nil || b.ID != id {
			continue
		}
		if ours := s.Members[id]; ours != nil && b.Seq <= ours.Seq {
			continue
		}
		s.Cards[id] = c
		changed = true
	}
	if changed {
		s.index()
	}
	return changed
}

// remove marks machine id as removed, for good, with a removal the owner key
// signs, and returns how many of this machine's connections to it it dropped.
func (s *State) remove(owner ed25519.PrivateKey, id string) int {
	s.Removals[id] = removal(owner, id)
	s.index()
	return s.dropConnects(id)
}

// dropConnects deletes this machine's connections to machine id, which has
// left the group, and returns how many there were.
func (s *State) dropConnects(id string) int {
	n := len(s.Connects)
	s.Connects = slices.DeleteFunc(s.Connects, func(c Connect) bool { return c.Peer == id })
	return n - len(s.Connects)
}

// connName names a connection as clowder ls lists it: <machine>/<share>.
func (s *State) connName(c Connect) string {
	name := "(removed)"
	if m := s.Members[c.Peer]; m != nil {
		name = m.Name
	}
	return name + "/" + c.Share
}

// uniqueName returns base, or base-2, base-3 and so on if another current
// member already has that name, for the machine id. Names are for people, so
// they stay unique in the group.
func (s *State) uniqueName(id, base string) string {
	taken := map[string]bool{}
	for mid, m := range s.Members {
		if mid != id && !m.Removed {
			taken[m.Name] = true
		}
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// peers returns the other machines in the group, sorted by name.
func (s *State) peers() []string {
	var ids []string
	for id, m := range s.Members {
		if id != s.ID() && !m.Removed {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return s.Members[ids[i]].Name < s.Members[ids[j]].Name })
	return ids
}

// owner returns the ID of the member that holds client key k. A key counts
// only if exactly one card announces it and that machine wasn't removed, so a
// removed machine's keys are refused even if another card lists them too.
func (s *State) owner(k key.NodePublic) (string, bool) {
	found, n := "", 0
	for id, m := range s.Members {
		if slices.Contains(m.ClientKeys, k) {
			found, n = id, n+1
		}
	}
	if m := s.Members[found]; n != 1 || m.Removed || found == s.ID() {
		return "", false
	}
	return found, true
}

// clientKeyFor returns the client key this machine dials peer id with. The
// first time, it hands the peer the spare key and announces a new spare.
func (s *State) clientKeyFor(id string) (key.NodePrivate, error) {
	if k, ok := s.Self.PeerKeys[id]; ok {
		return k, nil
	}
	k := s.Self.SpareKey
	s.Self.PeerKeys[id] = k
	s.Self.SpareKey = key.NewNode()
	s.touch()
	return k, nil
}

// find resolves a machine name to its ID.
func (s *State) find(name string) (string, error) {
	if name == s.Me().Name {
		return "", fmt.Errorf("%s is this machine", name)
	}
	var found []string
	for _, id := range s.peers() {
		if s.Members[id].Name == name {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no machine named %q; see clowder ls", name)
	default:
		return "", fmt.Errorf("more than one machine is named %q", name)
	}
}
