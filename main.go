// Command clowder pairs your machines into a private group over tailcat and
// lets them reach each other's ports and sockets.
package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

var version = "dev"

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
  clowder reset                        leave the group and start with a new identity

  clowder relay [<derp-map-url> | default]
                                       show or set this machine's relay map
  clowder up | down                    start or stop the background service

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
		fmt.Print(usage)
		return nil
	}
	cmd, args := args[0], args[1:]
	keyStdin := false
	if cmd == "invite" || cmd == "remove" {
		if i := slices.Index(args, "--owner-key-stdin"); i >= 0 {
			keyStdin, args = true, slices.Delete(args, i, i+1)
		}
	}
	want := func(min, max int) error {
		if len(args) < min || len(args) > max {
			return fmt.Errorf("wrong number of arguments to %s; see clowder help", cmd)
		}
		return nil
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "version", "--version":
		fmt.Println("clowder", version)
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
		if i := slices.Index(args, "--udp"); i >= 0 {
			proto, args = "udp", slices.Delete(args, i, i+1)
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
		if err := want(0, 0); err != nil {
			return err
		}
		return reset()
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
		_, err := ensureUp()
		return err
	case "down":
		if err := want(0, 0); err != nil {
			return err
		}
		return down()
	case "daemon":
		return runDaemon()
	}
	return fmt.Errorf("unknown command %q; see clowder help", cmd)
}

var shareName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func share(name, target, proto string) error {
	if !shareName.MatchString(name) {
		return errors.New("a share name is lowercase letters, digits and dashes")
	}
	parse := parseTarget
	if proto == "udp" {
		parse = parseUDPTarget
	}
	if _, _, err := parse(target); err != nil {
		return err
	}
	if _, err := update(func(s *State) error {
		sh, ok := s.Shares[name]
		if !ok {
			sh.Port = s.freeSharePort()
		}
		sh.Target, sh.Proto = target, proto
		s.Shares[name] = sh
		s.touch()
		return nil
	}); err != nil {
		return err
	}
	fmt.Printf("Sharing %s as %s.\n", target, name)
	return startIfNeeded()
}

func unshare(name string) error {
	_, err := update(func(s *State) error {
		if _, ok := s.Shares[name]; !ok {
			return fmt.Errorf("nothing is shared as %q", name)
		}
		delete(s.Shares, name)
		s.touch()
		return nil
	})
	return err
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
		err = awaitListener(c)
		if err == nil {
			fmt.Printf("%s/%s is on 127.0.0.1:%d.\n", machine, name, c.Port)
			return nil
		}
		if uerr := undoConnect(c, prev); uerr != nil {
			return fmt.Errorf("%w; undoing the connection: %v", err, uerr)
		}
		var inUse portInUse
		if port != 0 || try == 3 || !errors.As(err, &inUse) {
			return fmt.Errorf("%s/%s: %w", machine, name, err)
		}
	}
}

// saveConnect saves a connection to machine/name on port, or on a free port
// if port is 0. It returns the connection and the one it replaced, if any.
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

func disconnect(ref string) error {
	machine, name, err := splitRef(ref)
	if err != nil {
		return err
	}
	_, err = update(func(s *State) error {
		id, err := s.find(machine)
		if err != nil {
			return err
		}
		n := len(s.Connects)
		s.Connects = slices.DeleteFunc(s.Connects, func(c Connect) bool { return c.Peer == id && c.Share == name })
		if len(s.Connects) == n {
			return fmt.Errorf("not connected to %s", ref)
		}
		return nil
	})
	return err
}

func remove(machine string, in *ownerInput) error {
	st, err := read()
	if err != nil {
		return err
	}
	if _, err := st.find(machine); err != nil {
		return err
	}
	owner, err := in.key(st)
	if err != nil {
		return err
	}
	_, err = update(func(s *State) error {
		id, err := s.find(machine)
		if err != nil {
			return err
		}
		s.remove(owner, id)
		s.Connects = slices.DeleteFunc(s.Connects, func(c Connect) bool { return c.Peer == id })
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("Removed %s. The rest of the group drops it at their next sync.\n", machine)
	return nil
}

func relay(args []string) error {
	if len(args) == 0 {
		st, err := read()
		if err != nil {
			return err
		}
		if st.Relay == "" {
			fmt.Println("default (tailcat's public relays)")
		} else {
			fmt.Println(st.Relay)
		}
		return nil
	}
	url := args[0]
	if url == "default" {
		url = ""
	} else if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return errors.New("give the URL of a DERP map, or default")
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
		return nil
	}
	// The daemon picks its relay when it starts, so restart it.
	if !running() {
		fmt.Println("Relay set. clowder isn't running; it uses the new relay when it starts.")
		return nil
	}
	if err := down(); err != nil {
		return err
	}
	if _, err := ensureUp(); err != nil {
		return fmt.Errorf("relay set, but clowder isn't running: %w", err)
	}
	fmt.Println("Relay set. clowder restarted on it.")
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
		fmt.Println("clowder isn't running; start it with clowder up.")
		status = &Status{}
	case status == nil || status.PID != daemonPID():
		// The running daemon hasn't reported yet; an earlier one's
		// status claims nothing.
		status = &Status{}
	}
	if st.Me().Removed {
		fmt.Println("This machine was removed from its group.")
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tLINK\tSHARES")
	fmt.Fprintf(w, "%s (this machine)\t-\t%s\n", st.Me().Name, shareList(st.Me().Shares))
	for _, id := range st.peers() {
		m := st.Members[id]
		fmt.Fprintf(w, "%s\t%s\t%s\n", m.Name, link(status.Peers[id]), shareList(m.Shares))
	}
	w.Flush()

	if len(st.Shares) > 0 {
		fmt.Println()
		w = tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SHARED\tTARGET")
		for _, name := range sortedKeys(st.Shares) {
			fmt.Fprintf(w, "%s\t%s\n", name, st.Shares[name].Target)
		}
		w.Flush()
	}
	if len(st.Connects) > 0 {
		fmt.Println()
		w = tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "CONNECTED\tLOCAL")
		for _, c := range st.Connects {
			name := "(removed)"
			if m := st.Members[c.Peer]; m != nil {
				name = m.Name
			}
			fmt.Fprintf(w, "%s/%s\t%s\n", name, c.Share, local(status, c))
		}
		w.Flush()
	}
	return nil
}

// local says where a connection listens. It names 127.0.0.1:port only while
// the daemon reports holding that listener.
func local(s *Status, c Connect) string {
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
