package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// machine is another machine in a test group: its signing key and the client
// key it announces.
type machine struct {
	key    ed25519.PrivateKey
	id     string
	client key.NodePrivate
}

func newMachine() *machine {
	_, k, _ := ed25519.GenerateKey(nil)
	return &machine{key: k, id: keyID(pubOf(k)), client: key.NewNode()}
}

// card returns m's card with sequence seq, certified by person.
func (m *machine) card(person ed25519.PrivateKey, name string, seq uint64, edit ...func(*cardBody)) *Card {
	b := cardBody{ID: m.id, Seq: seq, Name: name, Addr: tailcat.Addr("tc" + name), ClientKeys: []key.NodePublic{m.client.Public()}}
	for _, f := range edit {
		f(&b)
	}
	return &Card{Signed: sign(m.key, "card", b), Cert: certify(person, m.id)}
}

// owners holds the owner key of each test group, by its public half.
var owners = map[string]ed25519.PrivateKey{}

func ownerOf(st *State) ed25519.PrivateKey { return owners[st.Self.Owner] }

// makeGroup gives st a new owner key and certifies st's machine with it.
func makeGroup(st *State) {
	k := newOwnerKey()
	owners[keyID(pubOf(k))] = k
	st.Self.Owner = keyID(pubOf(k))
	st.Self.Cert = certify(k, st.ID())
	st.touch()
	st.index()
}

func newGroup() *State {
	st := newState("")
	makeGroup(st)
	return st
}

func yes(string, string) bool { return true }

func cards(cs ...*Card) map[string]*Card {
	out := map[string]*Card{}
	for _, c := range cs {
		b, err := c.body()
		if err != nil {
			panic(err)
		}
		out[b.ID] = c
	}
	return out
}

func TestMerge(t *testing.T) {
	t.Run("adds unknown machines", func(t *testing.T) {
		st, x := newGroup(), newMachine()
		if !st.merge(cards(x.card(ownerOf(st), "x", 1)), nil) {
			t.Fatal("merge reported no change")
		}
		if st.Members[x.id] == nil {
			t.Fatal("x was not added")
		}
	})

	t.Run("newer card wins", func(t *testing.T) {
		st, x := newGroup(), newMachine()
		st.merge(cards(x.card(ownerOf(st), "old", 1)), nil)
		st.merge(cards(x.card(ownerOf(st), "new", 2)), nil)
		if got := st.Members[x.id].Name; got != "new" {
			t.Fatalf("name = %q, want new", got)
		}
		st.merge(cards(x.card(ownerOf(st), "old", 1)), nil)
		if got := st.Members[x.id].Name; got != "new" {
			t.Fatalf("an older card replaced a newer one: name = %q", got)
		}
		st.merge(cards(x.card(ownerOf(st), "same-seq", 2)), nil)
		if got := st.Members[x.id].Name; got != "new" {
			t.Fatalf("a card with the same sequence replaced the held one: name = %q", got)
		}
	})

	t.Run("removal is permanent", func(t *testing.T) {
		st, x := newGroup(), newMachine()
		st.merge(cards(x.card(ownerOf(st), "x", 1)), nil)
		st.remove(ownerOf(st), x.id)
		st.merge(cards(x.card(ownerOf(st), "x", 9)), nil)
		if !st.Members[x.id].Removed {
			t.Fatal("a newer card brought a removed machine back")
		}
		if got := st.peers(); len(got) != 0 {
			t.Fatalf("peers = %v after removal", got)
		}
	})

	t.Run("only this machine changes its own card", func(t *testing.T) {
		st := newGroup()
		other := newGroup()
		other.Self.Owner = st.Self.Owner
		// Another member signs a card under this machine's ID.
		forged := &Card{
			Signed: sign(other.Self.MachineKey, "card", cardBody{ID: st.ID(), Seq: 99, Name: "forged", Addr: "tcx"}),
			Cert:   certify(ownerOf(st), st.ID()),
		}
		st.merge(map[string]*Card{st.ID(): forged}, nil)
		if st.Me().Name == "forged" {
			t.Fatal("another machine's copy replaced this machine's card")
		}
		st.merge(nil, map[string]Signed{st.ID(): removal(ownerOf(other), st.ID())})
		if !st.Me().Removed {
			t.Fatal("a removal of this machine was ignored")
		}
	})
}

func TestForgedCardsAreRejected(t *testing.T) {
	st, c, b := newGroup(), newMachine(), newMachine()
	person := ownerOf(st)
	st.merge(cards(c.card(person, "c", 1), b.card(person, "b", 1)), nil)

	edited := c.card(person, "c", 5)
	edited.Body = bytes.Replace(edited.Body, []byte(`"name":"c"`), []byte(`"name":"x"`), 1)

	// b signs a card under c's ID: the signature isn't c's.
	resigned := &Card{Signed: sign(b.key, "card", cardBody{ID: c.id, Seq: 5, Name: "evil", Addr: "tcb"}), Cert: certify(person, c.id)}

	_, stranger, _ := ed25519.GenerateKey(nil)
	otherPerson := c.card(stranger, "evil", 5)

	wrongCert := c.card(person, "evil", 5)
	wrongCert.Cert = certify(person, b.id)

	signedAsCert := c.card(person, "evil", 5)
	signedAsCert.Cert = sign(person, "card", certBody{Person: keyID(pubOf(person)), Machine: c.id})

	for name, forged := range map[string]*Card{
		"edited after signing":            edited,
		"re-signed by another member":     resigned,
		"certified by another person":     otherPerson,
		"certificate for another machine": wrongCert,
		"certificate signed as a card":    signedAsCert,
	} {
		if st.merge(map[string]*Card{c.id: forged}, nil) {
			t.Errorf("%s: merge took a forged card", name)
		}
		if got := st.Members[c.id]; got.Name != "c" || got.Addr != "tcc" {
			t.Errorf("%s: c's card is now name=%s addr=%s", name, got.Name, got.Addr)
		}
	}
	// c's own next card is still taken.
	st.merge(cards(c.card(person, "c2", 2)), nil)
	if st.Members[c.id].Name != "c2" {
		t.Fatal("c's own newer card was refused")
	}
}

func TestRemovalsMustBeSignedByThePerson(t *testing.T) {
	st, c := newGroup(), newMachine()
	st.merge(cards(c.card(ownerOf(st), "c", 1)), nil)
	_, stranger, _ := ed25519.GenerateKey(nil)
	st.merge(nil, map[string]Signed{c.id: removal(stranger, c.id)})
	other := newMachine()
	st.merge(nil, map[string]Signed{c.id: removal(ownerOf(st), other.id)})
	if st.Members[c.id].Removed {
		t.Fatal("a removal not signed for c by the person removed c")
	}
}

func TestPlantedKeysAndGhostCardsGrantNothing(t *testing.T) {
	st, b, c := newGroup(), newMachine(), newMachine()
	person := ownerOf(st)
	planted := key.NewNode().Public()
	// b announces a key that c also announces, and an uncertified ghost
	// card carries another key.
	st.merge(cards(
		b.card(person, "b", 1, func(cb *cardBody) { cb.ClientKeys = append(cb.ClientKeys, planted) }),
		c.card(person, "c", 1, func(cb *cardBody) { cb.ClientKeys = append(cb.ClientKeys, planted) }),
	), nil)
	ghost := newMachine()
	g := ghost.card(person, "ghost", 1)
	g.Cert = Signed{}
	_, stranger, _ := ed25519.GenerateKey(nil)
	st.merge(cards(g, newMachine().card(stranger, "ghost2", 1)), nil)
	if len(st.Members) != 3 {
		t.Fatalf("merge took uncertified cards: %d members", len(st.Members))
	}
	st.remove(ownerOf(st), b.id)
	d := &daemon{st: st}
	for name, k := range map[string]key.NodePublic{"b's own": b.client.Public(), "planted": planted, "ghost": ghost.client.Public()} {
		if d.allow(k) {
			t.Errorf("%s key is allowed after b's removal", name)
		}
	}
	if !d.allow(c.client.Public()) {
		t.Error("c's own key is refused")
	}
}

func TestRemovalRevokesEveryKey(t *testing.T) {
	st, b := newGroup(), newMachine()
	keys := []key.NodePublic{b.client.Public(), key.NewNode().Public(), key.NewNode().Public()}
	st.merge(cards(b.card(ownerOf(st), "b", 1, func(cb *cardBody) { cb.ClientKeys = keys })), nil)
	d := &daemon{st: st}
	for _, k := range keys {
		if !d.allow(k) {
			t.Fatalf("key %v refused before removal", k)
		}
	}
	st.remove(ownerOf(st), b.id)
	for _, k := range keys {
		if d.allow(k) {
			t.Errorf("key %v allowed after removal", k)
		}
	}
}

func TestAllowRefusesEveryoneOnceThisMachineIsRemoved(t *testing.T) {
	st, b := newGroup(), newMachine()
	st.merge(cards(b.card(ownerOf(st), "b", 1)), nil)
	d := &daemon{st: st}
	if !d.allow(b.client.Public()) {
		t.Fatal("b refused")
	}
	st.remove(ownerOf(st), st.ID())
	if d.allow(b.client.Public()) {
		t.Fatal("a removed machine still admits clients")
	}
}

// A newer clowder may add fields to its card. A machine that doesn't know
// them passes the card on byte for byte, so it still verifies.
func TestUnknownFieldsSurviveRelay(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	relay, x := newGroup(), newMachine()
	person := ownerOf(relay)
	body := []byte(fmt.Sprintf(`{"id":%q,"seq":3,"name":"x","addr":"tcx","clientKeys":[%q],"future":{"a":[1,2]}}`, x.id, x.client.Public().String()))
	c := &Card{Signed: Signed{Body: body, Sig: ed25519.Sign(x.key, signed("card", body))}, Cert: certify(person, x.id)}
	if !relay.merge(map[string]*Card{x.id: c}, nil) {
		t.Fatal("the relaying machine refused the card")
	}
	// Through state.json and over the wire.
	if err := relay.save(); err != nil {
		t.Fatal(err)
	}
	relay, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(relay.msg())
	if err != nil {
		t.Fatal(err)
	}
	var got message
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	dst := newGroup()
	dst.Self.Owner = relay.Self.Owner
	dst.Self.Cert = certify(person, dst.ID())
	dst.touch()
	dst.index()
	if !dst.mergeMsg(got) {
		t.Fatal("the receiving machine refused the relayed card")
	}
	held := dst.Cards[x.id]
	if !bytes.Equal(held.Body, body) || !bytes.Contains(held.Body, []byte(`"future":{"a":[1,2]}`)) {
		t.Fatalf("the relayed card changed: %s", held.Body)
	}
	if _, err := held.verify(pubOf(person)); err != nil {
		t.Fatalf("the relayed card doesn't verify: %v", err)
	}
}

func TestClientKeysAreDistinctPerPeer(t *testing.T) {
	st := newGroup()
	seen := map[key.NodePublic]bool{}
	var ids []string
	for i := range 40 { // more than the 16 keys a machine used to hold
		m := newMachine()
		st.merge(cards(m.card(ownerOf(st), fmt.Sprint("m", i), 1)), nil)
		ids = append(ids, m.id)
		k, err := st.clientKeyFor(m.id)
		if err != nil {
			t.Fatal(err)
		}
		if seen[k.Public()] {
			t.Fatalf("peer %d shares a client key; a relay would drop one of them", i)
		}
		seen[k.Public()] = true
		if !slices.Contains(st.Me().ClientKeys, k.Public()) {
			t.Fatalf("peer %d's key isn't on this machine's card", i)
		}
	}
	if seen[st.Self.SpareKey.Public()] || !slices.Contains(st.Me().ClientKeys, st.Self.SpareKey.Public()) {
		t.Fatal("the spare key is in use or isn't announced")
	}
	first, _ := st.clientKeyFor(ids[0])
	if !seen[first.Public()] || len(seen) != 40 {
		t.Fatal("a peer's client key changed")
	}
	// The card that announces the keys verifies for the rest of the group.
	if _, err := st.Cards[st.ID()].verify(st.person()); err != nil {
		t.Fatal(err)
	}
}

// homeGroup makes the state in CLOWDER_HOME the first machine of a group and
// returns it.
func homeGroup(t *testing.T) *State {
	t.Helper()
	st, err := update(func(s *State) error { makeGroup(s); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestAdmit(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	st := homeGroup(t)
	owner := ownerOf(st)
	b := newMachine()
	if _, err := update(func(s *State) error {
		s.merge(cards(b.card(owner, "b", 1)), nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	joiner := newState("")
	hello := func(j *State) message {
		if j.Me().Addr == "" {
			j.Me().Addr = "tcjoiner"
			j.touch()
		}
		return message{Version: protocolVersion, ID: j.ID(), Cards: map[string]*Card{j.ID(): j.Cards[j.ID()]}, Person: j.Self.Owner}
	}

	t.Run("a joiner can't take an existing ID", func(t *testing.T) {
		// The joiner signs a card that claims b's ID.
		h := &Card{Signed: sign(joiner.Self.MachineKey, "card", cardBody{ID: b.id, Seq: 99, Name: "hijacked", Addr: "tce", ClientKeys: joiner.Me().ClientKeys})}
		if _, _, err := admit(message{Version: protocolVersion, ID: b.id, Cards: map[string]*Card{b.id: h}}, owner, yes); err == nil {
			t.Fatal("admit took a card for b that b didn't sign")
		}
		// b's own key, but another group's: already a member.
		other := newOwnerKey()
		own := b.card(other, "hijacked", 99)
		if _, _, err := admit(message{Version: protocolVersion, ID: b.id, Cards: map[string]*Card{b.id: own}, Person: keyID(pubOf(other))}, owner, yes); err == nil {
			t.Fatal("admit replaced a member's card")
		}
		s, _ := read()
		if m := s.Members[b.id]; m.Name != "b" {
			t.Fatalf("b's card is now %s", m.Name)
		}
	})

	t.Run("refuses this machine's ID", func(t *testing.T) {
		if _, _, err := admit(hello(st), owner, yes); err == nil {
			t.Fatal("admit took this machine's own card")
		}
	})

	t.Run("refuses a machine already in another group", func(t *testing.T) {
		m := hello(newGroup())
		m.Grouped = true
		if _, _, err := admit(m, owner, yes); err == nil {
			t.Fatal("admit took a machine from another group")
		}
	})

	t.Run("a declined join adds nothing", func(t *testing.T) {
		before, _ := read()
		var shown string
		_, _, err := admit(hello(joiner), owner, func(name, fp string) bool { shown = fp; return false })
		if !errors.Is(err, errDeclined) {
			t.Fatalf("admit = %v, want the decline", err)
		}
		if shown != fingerprint(joiner.ID()) {
			t.Fatalf("asked about fingerprint %q, want the joiner's %q", shown, fingerprint(joiner.ID()))
		}
		after, _ := read()
		if len(after.Cards) != len(before.Cards) || after.Members[joiner.ID()] != nil {
			t.Fatal("a declined join added a card")
		}
	})

	t.Run("adds a new machine and certifies it", func(t *testing.T) {
		reply, name, err := admit(hello(joiner), owner, yes)
		if err != nil || name == "" {
			t.Fatalf("admit: %v", err)
		}
		if reply.Person != st.Self.Owner {
			t.Fatal("the reply doesn't name the group's owner key")
		}
		if _, err := reply.Cards[joiner.ID()].verify(st.person()); err != nil {
			t.Fatalf("the joiner's card doesn't verify in the group: %v", err)
		}
		// Joining again with the same identity changes nothing.
		again := hello(joiner)
		again.Person, again.Grouped = st.Self.Owner, true
		if _, _, err := admit(again, owner, func(string, string) bool { t.Fatal("asked again"); return false }); err != nil {
			t.Fatalf("a second join failed: %v", err)
		}
	})

	t.Run("refuses a removed machine", func(t *testing.T) {
		if _, err := update(func(s *State) error { s.remove(owner, joiner.ID()); return nil }); err != nil {
			t.Fatal(err)
		}
		if _, _, err := admit(hello(joiner), owner, yes); err == nil {
			t.Fatal("admit took a removed machine back")
		}
	})

	t.Run("no limit on the group's size", func(t *testing.T) {
		for range 20 {
			if _, _, err := admit(hello(newState("")), owner, yes); err != nil {
				t.Fatal(err)
			}
		}
		s, _ := read()
		if n := len(s.peers()); n < 21 {
			t.Fatalf("%d peers", n)
		}
	})
}

func stdinWith(text string) *ownerInput {
	return &ownerInput{r: bufio.NewReader(strings.NewReader(text)), fromStdin: true}
}

func TestRemoveNeedsTheOwnerKey(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	st := homeGroup(t)
	owner := ownerOf(st)
	b, c := newMachine(), newMachine()
	if _, err := update(func(s *State) error {
		s.merge(cards(b.card(owner, "b", 1), c.card(owner, "c", 1)), nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{
		"no key":        "",
		"not a key":     "hunter2\n",
		"another group": formatOwnerKey(newOwnerKey()) + "\n",
	} {
		if err := remove("b", stdinWith(in)); err == nil {
			t.Errorf("%s: remove succeeded", name)
		}
	}
	if s, _ := read(); s.Members[b.id].Removed {
		t.Fatal("b was removed without the owner key")
	}
	if err := remove("b", stdinWith(formatOwnerKey(owner)+"\n")); err != nil {
		t.Fatal(err)
	}
	if s, _ := read(); !s.Members[b.id].Removed {
		t.Fatal("remove with the owner key didn't remove b")
	}
	// No file in the home holds the key.
	files, _ := os.ReadDir(homeDir())
	for _, f := range files {
		data, _ := os.ReadFile(filepath.Join(homeDir(), f.Name()))
		if bytes.Contains(data, []byte(formatOwnerKey(owner))) || bytes.Contains(data, owner.Seed()) {
			t.Errorf("%s holds the owner key", f.Name())
		}
	}
}

// Another member, which joined and so holds only the owner key's public
// half, removes with the key too; a member without it can neither certify a
// machine nor remove one.
func TestOnlyTheOwnerKeyCertifiesAndRemoves(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	first := newGroup()
	first.Me().Name = "first"
	first.touch()
	owner := ownerOf(first)
	if _, err := update(func(s *State) error {
		s.Self.Owner, s.Self.Cert = first.Self.Owner, certify(owner, s.ID())
		s.touch()
		s.index()
		s.merge(map[string]*Card{first.ID(): first.Cards[first.ID()]}, nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	member, _ := read()
	// The member signs a certificate and a removal with its own keys.
	ghost := newMachine()
	g := ghost.card(member.Self.MachineKey, "ghost", 1)
	member.merge(cards(g), map[string]Signed{first.ID(): removal(member.Self.MachineKey, first.ID())})
	if member.Members[ghost.id] != nil || member.Members[first.ID()].Removed {
		t.Fatal("a member's own key certified or removed a machine")
	}
	if err := remove(first.Me().Name, stdinWith(formatOwnerKey(owner)+"\n")); err != nil {
		t.Fatalf("a joined member couldn't remove with the owner key: %v", err)
	}
	if s, _ := read(); !s.Members[first.ID()].Removed {
		t.Fatal("the removal didn't take")
	}
}

func TestOversizedMessageIsRefused(t *testing.T) {
	big := append(bytes.Repeat([]byte("x"), maxMessage+10), '\n')
	var msg message
	if err := readMessage(bufio.NewReader(bytes.NewReader(big)), &msg); !errors.Is(err, errTooLong) {
		t.Fatalf("readMessage = %v, want errTooLong", err)
	}
	// The machine still answers the next message.
	var ok message
	if err := readMessage(bufio.NewReader(strings.NewReader(`{"v":1}`+"\n")), &ok); err != nil || ok.Version != 1 {
		t.Fatalf("a normal message after the long one: %v", err)
	}
}

func TestHandleControlRefusesNonMembers(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	st := homeGroup(t)
	b := newMachine()
	stranger := key.NewNode().Public()
	d := &daemon{st: st, status: map[string]*PeerStatus{}, peers: map[string]*peer{},
		peerKey: func(net.Addr) (key.NodePublic, bool) { return stranger, true }}
	server, client := net.Pipe()
	go d.handleControl(server)
	msg := message{Version: protocolVersion, ID: b.id, Cards: cards(b.card(ownerOf(st), "b", 1))}
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go writeMessage(client, msg)
	var reply message
	if err := readMessage(bufio.NewReader(client), &reply); err == nil {
		t.Fatal("a non-member got a reply")
	}
	if s, _ := read(); len(s.Cards) != 1 {
		t.Fatal("a non-member's message changed the state")
	}
}

// tailcat's DisconnectClient asks that AllowClient refuse a key before the key
// is disconnected, or the client reconnects at once.
func TestReconcileRevokesBeforeDisconnecting(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	b := newMachine()
	st, err := update(func(s *State) error {
		makeGroup(s)
		s.merge(cards(b.card(ownerOf(s), "b", 1)), nil)
		s.remove(ownerOf(s), b.id)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	old := newGroup()
	d := &daemon{st: old, peers: map[string]*peer{}, listeners: map[Connect]net.Listener{}, udpConns: map[Connect]net.PacketConn{}, status: map[string]*PeerStatus{}}
	var calls int
	d.disconnect = func(k key.NodePublic) {
		calls++
		// reconcile holds d.mu here, so read d.st directly.
		if _, ok := d.st.owner(k); ok || d.st == old {
			t.Errorf("disconnected %v while AllowClient would still admit it", k)
		}
	}
	d.reconcile(st)
	if calls == 0 {
		t.Fatal("reconcile disconnected none of b's keys")
	}
}

func TestOldStateAsksForReset(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	os.WriteFile(statePath(), []byte(`{"self":{},"members":{}}`), 0o600)
	if _, err := loadState(); err == nil || !bytes.Contains([]byte(err.Error()), []byte("clowder reset")) {
		t.Fatalf("loadState = %v; want a pointer to clowder reset", err)
	}
}

func TestReset(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	t.Setenv("CLOWDER_NO_SERVICE", "1")
	b := newMachine()
	before, err := update(func(s *State) error {
		makeGroup(s)
		s.Relay = "https://example.invalid/derp.json"
		s.merge(cards(b.card(ownerOf(s), "b", 1)), nil)
		s.remove(ownerOf(s), s.ID())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reset(true, nil); err != nil {
		t.Fatal(err)
	}
	after, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if after.ID() == before.ID() || after.Self.Owner != "" || len(after.Cards) != 1 || len(after.Removals) != 0 || after.Me().Removed {
		t.Fatal("reset kept the old identity or group")
	}
	if after.Relay != before.Relay {
		t.Fatal("reset dropped the relay setting")
	}
}

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{
		"8080":            "tcp 127.0.0.1:8080",
		"db.local:5432":   "tcp db.local:5432",
		"/tmp/s.sock":     "unix /tmp/s.sock",
		"unix:rel/s.sock": "unix rel/s.sock",
	} {
		n, a, err := parseTarget(in)
		if err != nil || n+" "+a != want {
			t.Errorf("parseTarget(%q) = %q %q, %v; want %s", in, n, a, err, want)
		}
	}
	for _, bad := range []string{"0", "70000", "web", ""} {
		if _, _, err := parseTarget(bad); err == nil {
			t.Errorf("parseTarget(%q) succeeded", bad)
		}
	}
	if _, _, err := parseUDPTarget("/tmp/s.sock"); err == nil {
		t.Error("a UDP share accepted a socket path")
	}
}

// Without --owner-key-stdin, the key comes only from a terminal.
func TestOwnerKeyNeedsATerminal(t *testing.T) {
	st := newGroup()
	r, w, _ := os.Pipe()
	defer r.Close()
	fmt.Fprintln(w, formatOwnerKey(ownerOf(st)))
	w.Close()
	in := &ownerInput{r: bufio.NewReader(r)}
	stdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = stdin }()
	if _, err := in.key(st); err == nil || !strings.Contains(err.Error(), "--owner-key-stdin") {
		t.Fatalf("key = %v; want a pointer to --owner-key-stdin", err)
	}
	if k, err := stdinWith(formatOwnerKey(ownerOf(st)) + "\ny\n").key(st); err != nil || !k.Equal(ownerOf(st)) {
		t.Fatalf("key from stdin: %v", err)
	}
	if _, err := stdinWith("").key(newState("")); err == nil {
		t.Fatal("a machine with no group took a key")
	}
}

// A member that sends an oversized control message gets no reply, and the
// daemon answers its next, normal one.
func TestHandleControlSurvivesAnOversizedMessage(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	st := homeGroup(t)
	b := newMachine()
	st, _ = update(func(s *State) error { s.merge(cards(b.card(ownerOf(s), "b", 1)), nil); return nil })
	d := &daemon{st: st, status: map[string]*PeerStatus{}, peers: map[string]*peer{},
		peerKey: func(net.Addr) (key.NodePublic, bool) { return b.client.Public(), true }}
	call := func(line []byte) (message, error) {
		server, client := net.Pipe()
		go d.handleControl(server)
		client.SetDeadline(time.Now().Add(5 * time.Second))
		go client.Write(line)
		var reply message
		err := readMessage(bufio.NewReader(client), &reply)
		client.Close()
		return reply, err
	}
	if _, err := call(append(bytes.Repeat([]byte("x"), maxMessage+1), '\n')); err == nil {
		t.Fatal("an oversized message got a reply")
	}
	reply, err := call([]byte(`{"v":1}` + "\n"))
	if err != nil || reply.ID != st.ID() {
		t.Fatalf("the next message: %v", err)
	}
}
