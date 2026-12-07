package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// controlPort is the tunnel port machines swap cards on, both when one joins
// through an invite and when members sync.
const controlPort = 7300

// protocolVersion is the version of the control messages. A machine refuses
// messages without one: they come from a clowder that doesn't sign cards.
const protocolVersion = 1

// message is one line of JSON on the control port. A caller sends one and
// reads one back.
type message struct {
	Version  int               `json:"v"`
	Error    string            `json:"error,omitempty"`
	ID       string            `json:"id,omitempty"`
	Cards    map[string]*Card  `json:"cards,omitempty"`
	Removals map[string]Signed `json:"removals,omitempty"`
	// Join only: the public owner key of the joiner's group and whether
	// it is in one, and in the reply, the inviting group's.
	Person  string `json:"person,omitempty"`
	Grouped bool   `json:"grouped,omitempty"`
}

// msg returns this machine's copy of the group, to send to a peer.
func (s *State) msg() message {
	return message{Version: protocolVersion, ID: s.ID(), Cards: s.Cards, Removals: s.Removals}
}

// mergeMsg folds a peer's copy of the group into s.
func (s *State) mergeMsg(m message) bool { return s.merge(m.Cards, m.Removals) }

// exchange sends msg on c and returns the reply.
func exchange(c net.Conn, msg message, timeout time.Duration) (message, error) {
	var reply message
	c.SetDeadline(time.Now().Add(timeout))
	if err := writeMessage(c, msg); err != nil {
		return reply, err
	}
	if err := readMessage(bufio.NewReader(c), &reply); err != nil {
		return reply, err
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	return reply, nil
}

// answer reads one message from c and replies with fn's result.
func answer(c net.Conn, timeout time.Duration, fn func(message) message) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	var msg message
	if err := readMessage(bufio.NewReader(c), &msg); err != nil {
		return
	}
	writeMessage(c, fn(msg))
}

// maxMessage is the longest control message line a machine reads. A longer
// one fails the exchange.
const maxMessage = 1 << 20

var errTooLong = errors.New("the message is too long")

func readMessage(r *bufio.Reader, msg *message) error {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > maxMessage {
			return errTooLong
		}
		line = append(line, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(line, msg)
	}
}

func writeMessage(c net.Conn, msg message) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = c.Write(append(b, '\n'))
	return err
}

// parseTarget turns a share target into a network and address to dial: a port
// on this machine, a host:port, or a Unix socket path.
func parseTarget(t string) (network, addr string, err error) {
	switch {
	case strings.HasPrefix(t, "/"):
		return "unix", t, nil
	case strings.HasPrefix(t, "unix:"):
		return "unix", strings.TrimPrefix(t, "unix:"), nil
	}
	if p, err := strconv.Atoi(t); err == nil {
		if p < 1 || p > 65535 {
			return "", "", fmt.Errorf("port %d is out of range", p)
		}
		return "tcp", net.JoinHostPort("127.0.0.1", t), nil
	}
	if _, _, err := net.SplitHostPort(t); err == nil {
		return "tcp", t, nil
	}
	return "", "", fmt.Errorf("%q is not a port, host:port, or socket path", t)
}

// parseUDPTarget turns a UDP share target, a port or host:port, into an
// address to dial.
func parseUDPTarget(t string) (network, addr string, err error) {
	network, addr, err = parseTarget(t)
	if err == nil && network != "tcp" {
		err = fmt.Errorf("a UDP share is a port or host:port, not %q", t)
	}
	return "udp", addr, err
}

func dialTarget(ctx context.Context, t string) (net.Conn, error) {
	network, addr, err := parseTarget(t)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

type closeWriter interface{ CloseWrite() error }

// pipe copies a and b into each other until both directions end.
func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}
