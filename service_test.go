package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"tailscale.com/tailcfg"
)

// TestRelayRegion checks that the saved region is the relay map's own: it is
// kept while the map has it, and replaced by one from the map when it doesn't,
// as with the made-up "regionID": 1 that older versions saved.
func TestRelayRegion(t *testing.T) {
	dm := &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{}}
	for id := tailcfg.DERPRegionID(900); id < 920; id++ {
		dm.Regions[id] = &tailcfg.DERPRegion{
			RegionID:   id,
			RegionCode: fmt.Sprint("r", id),
			Nodes:      []*tailcfg.DERPNode{{Name: fmt.Sprint(id, "a"), RegionID: id, HostName: "127.0.0.1", DERPPort: 1, STUNPort: -1}},
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(dm)
	}))
	defer ts.Close()

	// A fresh pick could land on the saved region by chance, so ask for the
	// saved one several times.
	for _, tc := range []struct {
		saved int
		keep  bool
	}{{911, true}, {911, true}, {911, true}, {911, true}, {911, true}, {saved: 1}, {saved: 0}} {
		st := &State{Relay: ts.URL}
		st.Self.RegionID = tc.saved
		r, err := relayRegion(st)
		if err != nil {
			t.Fatalf("saved %d: %v", tc.saved, err)
		}
		if dm.Regions[r.RegionID] == nil {
			t.Errorf("saved %d: got region %d, which isn't in the map", tc.saved, r.RegionID)
		}
		if tc.keep && int(r.RegionID) != tc.saved {
			t.Errorf("saved %d: got region %d, want the saved one", tc.saved, r.RegionID)
		}
	}
}

// TestOneDaemonPerHome checks that a second daemon can't take a home's lock
// while another process holds it, and that stopDaemon returns only once no
// process does.
func TestOneDaemonPerHome(t *testing.T) {
	if os.Getenv("CLOWDER_TEST_HOLD_LOCK") != "" {
		if _, err := lockDaemon(); err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		fmt.Println("locked")
		select {}
	}
	t.Setenv("CLOWDER_HOME", t.TempDir())
	if running() {
		t.Fatal("running() before any daemon started")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestOneDaemonPerHome$")
	cmd.Env = append(os.Environ(), "CLOWDER_TEST_HOLD_LOCK=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	exited := make(chan struct{})
	line, _ := bufio.NewReader(out).ReadString('\n')
	go func() { cmd.Wait(); close(exited) }()
	if strings.TrimSpace(line) != "locked" {
		t.Fatalf("helper: %q", line)
	}

	if pid := daemonPID(); pid != cmd.Process.Pid {
		t.Fatalf("daemonPID() = %d, want the holder %d", pid, cmd.Process.Pid)
	}
	if f, err := lockDaemon(); err == nil {
		f.Close()
		t.Fatal("a second daemon took the lock")
	} else if !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second lock: %v", err)
	}
	if err := stopDaemon(); err != nil {
		t.Fatal(err)
	}
	if running() {
		t.Fatal("running() after stopDaemon returned")
	}
	<-exited
}
