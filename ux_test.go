package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"tailscale.com/tailcfg"
)

func TestMain(m *testing.M) {
	out = io.Discard
	os.Exit(m.Run())
}

// capture runs fn with the commands' output going to a buffer.
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	out = &buf
	defer func() { out = io.Discard }()
	err := fn()
	return buf.String(), err
}

func webShare(b *cardBody) { b.Shares = map[string]cardShare{"web": {Port: 10000, Proto: "tcp"}} }

// groupWithB makes a group in CLOWDER_HOME with a member b that shares web.
func groupWithB(t *testing.T) (*State, *machine) {
	t.Helper()
	t.Setenv("CLOWDER_HOME", t.TempDir())
	homeGroup(t)
	b := newMachine()
	st, err := update(func(s *State) error {
		s.Me().Name = "a"
		s.touch()
		s.merge(cards(b.card(ownerOf(s), "b", 1, webShare)), nil)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, b
}

func TestConnectKeepsItsPort(t *testing.T) {
	groupWithB(t)
	first, prev, err := saveConnect("b", "web", 0)
	if err != nil || prev != nil {
		t.Fatalf("first connect: %v, replaced %v", err, prev)
	}
	again, prev, err := saveConnect("b", "web", 0)
	if err != nil || again != first || prev == nil || *prev != first {
		t.Fatalf("connecting again without a port moved %v to %v (%v)", first, again, err)
	}
	moved, prev, err := saveConnect("b", "web", first.Port+1)
	if err != nil || moved.Port != first.Port+1 || prev == nil || *prev != first {
		t.Fatalf("connecting with a port: %v, replaced %v (%v)", moved, prev, err)
	}
	if st, _ := read(); len(st.Connects) != 1 {
		t.Fatalf("%d connections saved, want 1", len(st.Connects))
	}
}

func TestShareSaysWhatItReplaced(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	if old, err := saveShare("web", "8080", "tcp"); err != nil || old != nil {
		t.Fatalf("first share: %v, %v", old, err)
	}
	before, _ := read()
	if old, err := saveShare("web", "8080", "tcp"); err != nil || old == nil {
		t.Fatalf("same share again: %v, %v", old, err)
	}
	if after, _ := read(); after.Me().Seq != before.Me().Seq {
		t.Fatal("sharing the same target again signed a new card")
	}
	old, err := saveShare("web", "9090", "tcp")
	if err != nil || old == nil || old.Target != "8080" {
		t.Fatalf("replacing: %v, %v", old, err)
	}
	if got, want := shareMessage("web", "9090", "tcp", old), "Replaced web (was 8080).\n"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
	if got := shareMessage("game", "27015", "udp", nil); !strings.Contains(got, "udp 27015") || !strings.Contains(got, "clowder unshare game") {
		t.Fatalf("new UDP share says %q", got)
	}
}

func TestUndoingNothingSucceeds(t *testing.T) {
	groupWithB(t)
	if msg, err := capture(t, func() error { return unshare("web") }); err != nil || !strings.Contains(msg, "nothing to do") {
		t.Fatalf("unshare of nothing: %q, %v", msg, err)
	}
	if msg, err := capture(t, func() error { return disconnect("b/web") }); err != nil || !strings.Contains(msg, "nothing to do") {
		t.Fatalf("disconnect of nothing: %q, %v", msg, err)
	}
	saveShare("web", "8080", "tcp")
	if msg, err := capture(t, func() error { return unshare("web") }); err != nil || msg != "Stopped sharing web.\n" {
		t.Fatalf("unshare: %q, %v", msg, err)
	}
	c, _, _ := saveConnect("b", "web", 0)
	if msg, err := capture(t, func() error { return disconnect("b/web") }); err != nil || !strings.Contains(msg, "Disconnected b/web") {
		t.Fatalf("disconnect: %q, %v", msg, err)
	}
	if st, _ := read(); len(st.Connects) != 0 {
		t.Fatalf("disconnect left %v", c)
	}
	if _, err := capture(t, func() error { return disconnect("a/web") }); err == nil || !strings.Contains(err.Error(), "a is this machine") {
		t.Fatalf("disconnect from this machine: %v", err)
	}
}

// A connection to a machine goes when its removal arrives, and disconnect
// clears a leftover one by the name ls shows.
func TestRemovalDropsConnections(t *testing.T) {
	st, b := groupWithB(t)
	saveConnect("b", "web", 0)
	other := newState("")
	other.Self.Owner = st.Self.Owner
	if !other.merge(nil, map[string]Signed{b.id: removal(ownerOf(st), b.id)}) {
		t.Fatal("merge ignored the removal")
	}
	st, _ = update(func(s *State) error {
		s.merge(nil, other.Removals)
		return nil
	})
	if len(st.Connects) != 0 {
		t.Fatalf("connections to the removed b remain: %v", st.Connects)
	}

	// A leftover from before, to a machine this one no longer knows.
	update(func(s *State) error {
		s.Connects = append(s.Connects, Connect{Peer: "gone", Share: "web", Port: 1}, Connect{Peer: b.id, Share: "web", Port: 2})
		return nil
	})
	msg, err := capture(t, list)
	if err != nil || !strings.Contains(msg, "(removed)/web") || !strings.Contains(msg, "b/web") {
		t.Fatalf("ls: %q, %v", msg, err)
	}
	for _, ref := range []string{"(removed)/web", "b/web"} {
		if msg, err := capture(t, func() error { return disconnect(ref) }); err != nil || !strings.Contains(msg, "Disconnected") {
			t.Fatalf("disconnect %s: %q, %v", ref, msg, err)
		}
	}
	if st, _ := read(); len(st.Connects) != 0 {
		t.Fatalf("leftovers remain: %v", st.Connects)
	}
}

func TestRemoveSaysWhatItDropped(t *testing.T) {
	st, _ := groupWithB(t)
	saveConnect("b", "web", 0)
	msg, err := capture(t, func() error { return remove("b", stdinWith(formatOwnerKey(ownerOf(st))+"\n")) })
	if err != nil || !strings.Contains(msg, "Removed b and this machine's 1 connection to it") {
		t.Fatalf("remove: %q, %v", msg, err)
	}
	if err := remove("a", stdinWith("")); err == nil || !strings.Contains(err.Error(), "a is this machine") {
		t.Fatalf("remove of this machine: %v", err)
	}
}

func TestLsShowsProtocolsAndGoneShares(t *testing.T) {
	_, b := groupWithB(t)
	saveShare("game", "27015", "udp")
	saveConnect("b", "web", 0)
	// b stops sharing web.
	st, _ := update(func(s *State) error {
		s.merge(cards(b.card(ownerOf(s), "b", 2)), nil)
		return nil
	})
	if got := local(st, &Status{}, st.Connects[0]); !strings.Contains(got, "share removed") {
		t.Fatalf("a connection to a gone share is listed as %q", got)
	}
	msg, _ := capture(t, list)
	if !strings.Contains(msg, "SHARED  PROTO") || !strings.Contains(msg, "udp    27015") || !strings.Contains(msg, "b/web      tcp") {
		t.Fatalf("ls doesn't show protocols:\n%s", msg)
	}
}

func TestRelayRefusesAURLWithoutAMap(t *testing.T) {
	t.Setenv("CLOWDER_HOME", t.TempDir())
	t.Setenv("CLOWDER_NO_SERVICE", "1")
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(&tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{900: {RegionID: 900}}})
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }))
	defer bad.Close()
	for _, url := range []string{bad.URL, "http://127.0.0.1:1/nope.json"} {
		if err := relay([]string{url}); err == nil || !strings.Contains(err.Error(), "nothing changed") {
			t.Fatalf("relay %s: %v", url, err)
		}
		if st, _ := read(); st.Relay != "" {
			t.Fatalf("relay %s was saved", url)
		}
	}
	if err := relay([]string{good.URL}); err != nil {
		t.Fatal(err)
	}
	if st, _ := read(); st.Relay != good.URL {
		t.Fatal("a good relay map wasn't saved")
	}
}

func TestJoinNames(t *testing.T) {
	st, b := groupWithB(t)
	if got := st.uniqueName("new", "b"); got != "b-2" {
		t.Fatalf("a name a member uses became %q", got)
	}
	if got := st.uniqueName("new", "a"); got != "a-2" {
		t.Fatalf("this machine's name became %q", got)
	}
	if got := st.uniqueName(b.id, "b"); got != "b" {
		t.Fatalf("b's own name became %q", got)
	}
	st.remove(ownerOf(st), b.id)
	if got := st.uniqueName("new", "b"); got != "b" {
		t.Fatalf("a removed machine's name became %q", got)
	}
	// The inviter reports the name the joiner takes.
	joiner := newState("b")
	joiner.Me().Addr = "tcjoiner"
	joiner.touch()
	hello := message{Version: protocolVersion, ID: joiner.ID(), Cards: map[string]*Card{joiner.ID(): joiner.Cards[joiner.ID()]}}
	_, name, err := admit(hello, ownerOf(st), yes)
	if err != nil || name != "b-2" {
		t.Fatalf("admit named the joiner %q (%v); b is still listed on disk", name, err)
	}
}

func TestResetAsksFirst(t *testing.T) {
	t.Setenv("CLOWDER_NO_SERVICE", "1")
	groupWithB(t)
	saveShare("web", "8080", "tcp")
	saveConnect("b", "web", 0)
	before, _ := read()
	msg, err := capture(t, func() error { return reset(false, stdinWith("n\n")) })
	if err == nil {
		t.Fatal("reset went ahead without a yes")
	}
	for _, want := range []string{"1 share (web)", "1 connection (b/web)", "clowder remove a", "Reset this machine? [y/N]"} {
		if !strings.Contains(msg, want) {
			t.Errorf("reset's question doesn't say %q:\n%s", want, msg)
		}
	}
	if st, _ := read(); st.ID() != before.ID() {
		t.Fatal("a declined reset changed the identity")
	}
	if _, err := capture(t, func() error { return reset(false, stdinWith("y\n")) }); err != nil {
		t.Fatal(err)
	}
	after, _ := read()
	if after.ID() == before.ID() || after.Me().Name != "a" {
		t.Fatalf("reset kept the identity, or renamed a to %q", after.Me().Name)
	}
}

func TestDefaultHome(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	for _, tc := range []struct {
		goos string
		vars map[string]string
		want string
	}{
		{"darwin", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "/s"}, "/h/Library/Application Support/clowder"},
		{"linux", map[string]string{"HOME": "/h"}, "/h/.local/state/clowder"},
		{"linux", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "/s"}, "/s/clowder"},
		{"linux", map[string]string{"HOME": "/h", "XDG_STATE_HOME": "rel"}, "/h/.local/state/clowder"},
	} {
		if got := defaultHome(tc.goos, env(tc.vars)); got != tc.want {
			t.Errorf("%s %v: %s, want %s", tc.goos, tc.vars, got, tc.want)
		}
	}
}

func TestBuildVersion(t *testing.T) {
	info := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: v}}, true }
	}
	for _, tc := range []struct{ set, module, want string }{
		{"v1.0.0", "v0.9.0", "v1.0.0"},
		{"", "v0.1.1", "v0.1.1"},
		{"", "(devel)", "dev"},
	} {
		if got := buildVersion(tc.set, info(tc.module)); got != tc.want {
			t.Errorf("set %q, module %q: %s, want %s", tc.set, tc.module, got, tc.want)
		}
	}
}

func TestStableExe(t *testing.T) {
	prefix := t.TempDir()
	cellar := filepath.Join(prefix, "Cellar", "clowder", "0.1.1", "bin", "clowder")
	if got := stableExe(cellar); got != cellar {
		t.Fatalf("without the link: %s", got)
	}
	os.MkdirAll(filepath.Join(prefix, "bin"), 0o755)
	os.WriteFile(filepath.Join(prefix, "bin", "clowder"), nil, 0o755)
	if got, want := stableExe(cellar), filepath.Join(prefix, "bin", "clowder"); got != want {
		t.Fatalf("stableExe(%s) = %s, want %s", cellar, got, want)
	}
	if got := stableExe("/usr/local/bin/clowder"); got != "/usr/local/bin/clowder" {
		t.Fatalf("a plain path became %s", got)
	}
}
