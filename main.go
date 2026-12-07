// Command clowder pairs your machines into a private group over tailcat and
// lets them reach each other's ports and sockets.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"tailscale.com/tailcfg"
)

// version is set at build time with -ldflags "-X main.version=...". Without
// it, clowder reports the module version Go recorded in the binary.
var version = ""

// out is where commands print what they did. Tests replace it.
var out io.Writer = os.Stdout

const usage = `clowder pairs your machines into a private group over tailcat.

Usage:
  clowder invite [--owner-key-stdin]   print a one-time code for another machine
  clowder join <code>                  join the group that made the code
  clowder ls                           list machines, shares and connections

  clowder share [--udp] <name> <target>
                                       let your machines reach a port, host:port
                                       or socket; --udp shares a UDP port
  clowder unshare <name>
  clowder connect <machine>/<share> [port]
                                       reach a machine's share on 127.0.0.1
  clowder disconnect <machine>/<share>
  clowder nc <machine>/<share>         connect stdin and stdout to a TCP share
  clowder remove [--owner-key-stdin] <machine>
                                       remove a machine from the group
  clowder reset [--yes]                forget this machine's identity and group

  clowder relay [<derp-map-url> | default]
                                       show or set this machine's relay map
  clowder up | down                    start or stop the background service
  clowder version                      print clowder's version

invite and remove ask for the owner key, which the first invite on a new
machine creates. --owner-key-stdin reads it, and invite's answer, from stdin.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "clowder:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return nil
	}
	cmd, args := args[0], args[1:]
	takeFlag := func(name string) bool {
		if i := slices.Index(args, name); i >= 0 {
			args = slices.Delete(args, i, i+1)
			return true
		}
		return false
	}
	keyStdin := false
	if cmd == "invite" || cmd == "remove" {
		keyStdin = takeFlag("--owner-key-stdin")
	}
	want := func(min, max int) error {
		if len(args) < min || len(args) > max {
			return fmt.Errorf("wrong number of arguments to %s; see clowder help", cmd)
		}
		return nil
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	case "version", "--version":
		fmt.Fprintln(out, "clowder", versionString())
		return nil
	case "invite":
		if err := want(0, 0); err != nil {
			return err
		}
		return invite(newOwnerInput(keyStdin))
	case "join":
		if err := want(1, 1); err != nil {
			return err
		}
		return join(args[0])
	case "ls":
		if err := want(0, 0); err != nil {
			return err
		}
		return list()
	case "share":
		proto := "tcp"
		if takeFlag("--udp") {
			proto = "udp"
		}
		if err := want(2, 2); err != nil {
			return err
		}
		return share(args[0], args[1], proto)
	case "unshare":
		if err := want(1, 1); err != nil {
			return err
		}
		return unshare(args[0])
	case "connect":
		if err := want(1, 2); err != nil {
			return err
		}
		port := ""
		if len(args) == 2 {
			port = args[1]
		}
		return connect(args[0], port)
	case "disconnect":
		if err := want(1, 1); err != nil {
			return err
		}
		return disconnect(args[0])
	case "nc":
		if err := want(1, 1); err != nil {
			return err
		}
		return nc(args[0])
	case "reset":
		yes := takeFlag("--yes")
		if err := want(0, 0); err != nil {
			return err
		}
		return reset(yes, newOwnerInput(false))
	case "remove":
		if err := want(1, 1); err != nil {
			return err
		}
		return remove(args[0], newOwnerInput(keyStdin))
	case "relay":
		if err := want(0, 1); err != nil {
			return err
		}
		return relay(args)
	case "up":
		if err := want(0, 0); err != nil {
			return err
		}
		return upCmd()
	case "down":
		if err := want(0, 0); err != nil {
			return err
		}
		return downCmd()
	case "daemon":
		return runDaemon()
	}
	return fmt.Errorf("unknown command %q; see clowder help", cmd)
}

func versionString() string { return buildVersion(version, debug.ReadBuildInfo) }

// buildVersion returns the version set at build time, or else the module
// version in the binary's build information, or else "dev".
func buildVersion(set string, info func() (*debug.BuildInfo, bool)) string {
	if set != "" {
		return set
	}
	if bi, ok := info(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

var shareName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func share(name, target, proto string) error {
	old, err := saveShare(name, target, proto)
	if err != nil {
		return err
	}
	fmt.Fprint(out, shareMessage(name, target, proto, old))
	return startIfNeeded()
}

// shareMessage says what sharing target as name did, given the share it
// replaced, if any.
func shareMessage(name, target, proto string, old *Share) string {
	switch {
	case old == nil:
		return fmt.Sprintf("Sharing %s as %s. Undo with clowder unshare %s.\n", shareTarget(target, proto), name, name)
	case old.Target == target && old.Proto == proto:
		return fmt.Sprintf("Already sharing %s as %s.\n", shareTarget(target, proto), name)
	default:
		return fmt.Sprintf("Replaced %s (was %s).\n", name, shareTarget(old.Target, old.Proto))
	}
}

// saveShare shares target as name and returns the share it replaced, if any.
// Sharing the same target again changes nothing.
func saveShare(name, target, proto string) (*Share, error) {
	if !shareName.MatchString(name) {
		return nil, errors.New("a share name is lowercase letters, digits and dashes")
	}
	parse := parseTarget
	if proto == "udp" {
		parse = parseUDPTarget
	}
	if _, _, err := parse(target); err != nil {
		return nil, err
	}
	var old *Share
	_, err := update(func(s *State) error {
		sh, ok := s.Shares[name]
		if ok {
			prev := sh
			old = &prev
			if sh.Target == target && sh.Proto == proto {
				return nil
			}
		} else {
			sh.Port = s.freeSharePort()
		}
		sh.Target, sh.Proto = target, proto
		s.Shares[name] = sh
		s.touch()
		return nil
	})
	return old, err
}

// shareTarget names a share's target with its protocol if that's UDP.
func shareTarget(target, proto string) string {
	if proto == "udp" {
		return "udp " + target
	}
	return target
}

func unshare(name string) error {
	found := false
	if _, err := update(func(s *State) error {
		if _, found = s.Shares[name]; found {
			delete(s.Shares, name)
			s.touch()
		}
		return nil
	}); err != nil {
		return err
	}
	if !found {
		fmt.Fprintf(out, "Nothing is shared as %s; nothing to do.\n", name)
		return nil
	}
	fmt.Fprintf(out, "Stopped sharing %s.\n", name)
	return nil
}

func splitRef(ref string) (machine, share string, err error) {
	machine, share, ok := strings.Cut(ref, "/")
	if !ok || machine == "" || share == "" {
		return "", "", errors.New("name a share as <machine>/<share>, as clowder ls shows it")
	}
	return machine, share, nil
}

// connect saves the connection and waits for the daemon to report whether it
// listens on the port, so that success is only claimed for a held listener.
// A failed connect leaves the saved connections as they were. A port clowder
// picked itself is picked again if something takes it first.
func connect(ref, portArg string) error {
	machine, name, err := splitRef(ref)
	if err != nil {
		return err
	}
	port := 0
	if portArg != "" {
		if port, err = strconv.Atoi(portArg); err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("%q is not a port", portArg)
		}
	}
	for try := 1; ; try++ {
		c, prev, err := saveConnect(machine, name, port)
		if err != nil {
			return err
		}
		kept := prev != nil && *prev == c
		err = awaitListener(c)
		if err == nil {
			switch {
			case kept:
				fmt.Fprintf(out, "%s is already on 127.0.0.1:%d.\n", ref, c.Port)
			case prev != nil:
				fmt.Fprintf(out, "Moved %s from 127.0.0.1:%d to 127.0.0.1:%d.\n", ref, prev.Port, c.Port)
			default:
				fmt.Fprintf(out, "%s is on 127.0.0.1:%d. Undo with clowder disconnect %s.\n", ref, c.Port, ref)
			}
			return nil
		}
		if kept {
			// The connection was already saved; leave it to the daemon,
			// which keeps trying.
			return fmt.Errorf("%s: %w", ref, err)
		}
		if uerr := undoConnect(c, prev); uerr != nil {
			return fmt.Errorf("%w; undoing the connection: %v", err, uerr)
		}
		var inUse portInUse
		if port != 0 || try == 3 || !errors.As(err, &inUse) {
			return fmt.Errorf("%s: %w", ref, err)
		}
	}
}

// saveConnect saves a connection to machine/name on port. If port is 0, it
// keeps the port of an existing connection, or else picks a free one. It
// returns the connection and the one it replaced, if any, which is the same
// connection when nothing changed.
func saveConnect(machine, name string, port int) (Connect, *Connect, error) {
	var c Connect
	var prev *Connect
	_, err := update(func(s *State) error {
		id, err := s.find(machine)
		if err != nil {
			return err
		}
		if _, ok := s.Members[id].Shares[name]; !ok {
			return fmt.Errorf("%s doesn't share %q; see clowder ls", machine, name)
		}
		if i := slices.IndexFunc(s.Connects, func(x Connect) bool { return x.Peer == id && x.Share == name }); i >= 0 {
			p := s.Connects[i]
			prev = &p
			s.Connects = slices.Delete(s.Connects, i, i+1)
			if port == 0 {
				port = p.Port
			}
		}
		if port == 0 {
			if port, err = freeLocalPort(); err != nil {
				return err
			}
		}
		c = Connect{Peer: id, Share: name, Port: port}
		s.Connects = append(s.Connects, c)
		return nil
	})
	return c, prev, err
}

// undoConnect removes c and puts back prev, the connection c replaced.
func undoConnect(c Connect, prev *Connect) error {
	_, err := update(func(s *State) error {
		s.Connects = slices.DeleteFunc(s.Connects, func(x Connect) bool { return x == c })
		if prev != nil && !slices.ContainsFunc(s.Connects, func(x Connect) bool { return x.Peer == c.Peer && x.Share == c.Share }) {
			s.Connects = append(s.Connects, *prev)
		}
		return nil
	})
	return err
}

// portInUse is a bind failure because something else holds the port.
type portInUse string

func (e portInUse) Error() string { return string(e) }

// awaitListener starts the daemon if needed and waits until it reports on c
// for a state.json at least as new as the one that saved c.
func awaitListener(c Connect) error {
	fi, err := os.Stat(statePath())
	if err != nil {
		return err
	}
	saved := fi.ModTime()
	if err := startIfNeeded(); err != nil {
		return err
	}
	deadline := time.Now().Add(callTimeout)
	for time.Now().Before(deadline) {
		s, err := readStatus()
		if err == nil && !s.StateMod.Before(saved) {
			cs, ok := s.connStatus(c)
			switch {
			case !ok:
				return errors.New("the connection was replaced before clowder could listen")
			case cs.Error == "":
				return nil
			case strings.Contains(cs.Error, "address already in use"):
				return portInUse(cs.Error)
			default:
				return errors.New(cs.Error)
			}
		}
		if !running() {
			return fmt.Errorf("clowder stopped; see %s", logPath())
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("clowder didn't report on the connection; see %s", logPath())
}

// freeLocalPort returns a port that is free now. Something else can take it
// before the daemon listens, which connect detects.
func freeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// disconnect drops the connections that clowder ls lists as ref, including
// one to a machine that has since left the group.
func disconnect(ref string) error {
	machine, _, err := splitRef(ref)
	if err != nil {
		return err
	}
	var gone []Connect
	if _, err := update(func(s *State) error {
		if machine == s.Me().Name {
			return fmt.Errorf("%s is this machine", machine)
		}
		s.Connects = slices.DeleteFunc(s.Connects, func(c Connect) bool {
			if s.connName(c) == ref {
				gone = append(gone, c)
				return true
			}
			return false
		})
		return nil
	}); err != nil {
		return err
	}
	if len(gone) == 0 {
		fmt.Fprintf(out, "Not connected to %s; nothing to do.\n", ref)
		return nil
	}
	fmt.Fprintf(out, "Disconnected %s from 127.0.0.1:%d.\n", ref, gone[0].Port)
	return nil
}

func remove(machine string, in *ownerInput) error {
	st, err := read()
	if err != nil {
		return err
	}
	if _, err := st.find(machine); err != nil {
		if machine == st.Me().Name {
			err = fmt.Errorf("%w; to leave the group, run clowder reset here", err)
		}
		return err
	}
	owner, err := in.key(st)
	if err != nil {
		return err
	}
	dropped := 0
	if _, err = update(func(s *State) error {
		id, err := s.find(machine)
		if err != nil {
			return err
		}
		dropped = s.remove(owner, id)
		return nil
	}); err != nil {
		return err
	}
	what := machine
	if dropped > 0 {
		what += " and this machine's " + count(dropped, "connection") + " to it"
	}
	fmt.Fprintf(out, "Removed %s. The rest of the group drops it at their next sync; on %s, clowder reset clears it.\n", what, machine)
	return nil
}

// count says "1 thing" or "n things".
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func relay(args []string) error {
	if len(args) == 0 {
		st, err := read()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, relayName(st.Relay))
		return nil
	}
	url := args[0]
	if url == "default" {
		url = ""
	} else if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return errors.New("give the URL of a DERP map, or default")
	} else if err := checkRelayMap(url); err != nil {
		return fmt.Errorf("%s doesn't serve a relay map (%v); nothing changed", url, err)
	}
	changed := false
	if _, err := update(func(s *State) error {
		if s.Relay != url {
			s.Relay = url
			// The address names the relay region, so pick one again.
			s.Self.RegionID = 0
			changed = true
		}
		return nil
	}); err != nil {
		return err
	}
	if !changed {
		fmt.Fprintf(out, "The relay is already %s.\n", relayName(url))
		return nil
	}
	// The daemon picks its relay when it starts, so restart it.
	if !running() {
		fmt.Fprintf(out, "Relay set to %s. clowder isn't running; it uses the new relay when it starts.\n", relayName(url))
		return nil
	}
	if err := down(); err != nil {
		return err
	}
	if _, err := ensureUp(); err != nil {
		return fmt.Errorf("relay set, but clowder isn't running: %w", err)
	}
	undo := " Undo with clowder relay default."
	if url == "" {
		undo = ""
	}
	fmt.Fprintf(out, "Relay set to %s, and clowder restarted on it.%s\n", relayName(url), undo)
	return nil
}

func relayName(url string) string {
	if url == "" {
		return "default (tailcat's public relays)"
	}
	return url
}

// checkRelayMap fetches the DERP map at url and checks that it names at
// least one region.
func checkRelayMap(url string) error {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	var dm tailcfg.DERPMap
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&dm); err != nil {
		return err
	}
	if len(dm.Regions) == 0 {
		return errors.New("it names no regions")
	}
	return nil
}

// startIfNeeded starts the service once there's something for it to do.
func startIfNeeded() error {
	if running() {
		return nil
	}
	_, err := ensureUp()
	return err
}

func list() error {
	st, err := read()
	if err != nil {
		return err
	}
	status, _ := readStatus()
	switch {
	case !running():
		fmt.Fprintln(out, "clowder isn't running; start it with clowder up.")
		status = &Status{}
	case status == nil || status.PID != daemonPID():
		// The running daemon hasn't reported yet; an earlier one's
		// status claims nothing.
		status = &Status{}
	}
	if st.Me().Removed {
		fmt.Fprintln(out, "This machine was removed from its group.")
	}

	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tLINK\tSHARES")
	fmt.Fprintf(w, "%s (this machine)\t-\t%s\n", st.Me().Name, shareList(st.Me().Shares))
	for _, id := range st.peers() {
		m := st.Members[id]
		fmt.Fprintf(w, "%s\t%s\t%s\n", m.Name, link(status.Peers[id]), shareList(m.Shares))
	}
	w.Flush()

	if len(st.Shares) > 0 {
		fmt.Fprintln(out)
		w = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SHARED\tPROTO\tTARGET")
		for _, name := range sortedKeys(st.Shares) {
			sh := st.Shares[name]
			fmt.Fprintf(w, "%s\t%s\t%s\n", name, sh.Proto, sh.Target)
		}
		w.Flush()
	}
	if len(st.Connects) > 0 {
		fmt.Fprintln(out)
		w = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "CONNECTED\tPROTO\tLOCAL")
		for _, c := range st.Connects {
			proto := "tcp"
			if m := st.Members[c.Peer]; m != nil && m.UDP[c.Share] {
				proto = "udp"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", st.connName(c), proto, local(st, status, c))
		}
		w.Flush()
	}
	return nil
}

// local says where a connection listens. It names 127.0.0.1:port only while
// the daemon reports holding that listener, and says so when the share is
// gone.
func local(st *State, s *Status, c Connect) string {
	m := st.Members[c.Peer]
	if m == nil || m.Removed {
		return fmt.Sprintf("machine removed (port %d)", c.Port)
	}
	if _, ok := m.Shares[c.Share]; !ok {
		return fmt.Sprintf("share removed (port %d)", c.Port)
	}
	cs, ok := s.connStatus(c)
	switch {
	case !ok:
		return fmt.Sprintf("not listening (port %d)", c.Port)
	case cs.Error != "":
		return fmt.Sprintf("not listening (port %d): %s", c.Port, cs.Error)
	default:
		return fmt.Sprintf("127.0.0.1:%d", c.Port)
	}
}

func link(ps *PeerStatus) string {
	switch {
	case ps == nil:
		return "waiting"
	case ps.Error != "" && ps.Seen.IsZero():
		return "unreachable"
	case ps.Error != "":
		return "unreachable, seen " + ago(ps.Seen)
	case ps.Path != "":
		return ps.Path + ", " + ago(ps.Seen)
	default:
		return ago(ps.Seen)
	}
}

func ago(t time.Time) string {
	d := time.Since(t).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	return d.Round(time.Minute).String() + " ago"
}

func shareList(shares map[string]uint16) string {
	if len(shares) == 0 {
		return "-"
	}
	return strings.Join(sortedKeys(shares), ", ")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
