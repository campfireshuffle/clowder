package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
)

// inviteTTL is how long an invite code works if nobody uses it.
const inviteTTL = 10 * time.Minute

// joinTimeout bounds the join exchange, which waits for a person to accept.
const joinTimeout = 5 * time.Minute

var errDeclined = errors.New("the inviting machine declined")

// invite prints a one-time code and adds the first machine that joins with
// it, once the person here accepts it. The first invite on a machine that
// has no group yet creates the owner key and shows it once.
func invite(in *ownerInput) error {
	st, err := ensureUp()
	if err != nil {
		return err
	}
	var owner ed25519.PrivateKey
	if st.Self.Owner == "" {
		owner = newOwnerKey()
		if st, err = update(func(s *State) error {
			s.Self.Owner = keyID(pubOf(owner))
			s.Self.Cert = certify(owner, s.ID())
			s.touch()
			s.index()
			return nil
		}); err != nil {
			return err
		}
		fmt.Printf("This is your owner key. clowder shows it only this once and stores it nowhere.\nSave this in your password manager; invite and remove ask for it.\n\n  %s\n\n", formatOwnerKey(owner))
	} else if owner, err = in.key(st); err != nil {
		return err
	}

	joined := make(chan error, 1)
	var once sync.Once
	srv := &tailcat.Server{
		Logf:       tailcatLogf(),
		DERPMapURL: st.Relay,
	}
	srv.OnTCP = func(port uint16) func(net.Conn) {
		if port != controlPort {
			return nil
		}
		return func(c net.Conn) {
			used := true
			once.Do(func() { used = false })
			if used {
				answer(c, callTimeout, func(message) message {
					return message{Version: protocolVersion, Error: "this invite code was already used"}
				})
				return
			}
			answer(c, joinTimeout, func(msg message) message {
				asked := ""
				ask := func(name, fp string) bool {
					asked = name
					fmt.Printf("%s wants to join, with fingerprint %s.\nCheck that it shows the same fingerprint.\n", name, fp)
					return in.confirm("Accept?")
				}
				reply, name, err := admit(msg, owner, ask)
				if err != nil {
					joined <- err
					return message{Version: protocolVersion, Error: err.Error()}
				}
				if asked != "" && name != asked {
					fmt.Printf("%s joined as %s, since another machine is named %s.\n", asked, name, asked)
				} else {
					fmt.Printf("%s joined.\n", name)
				}
				joined <- nil
				return reply
			})
		}
	}
	if err := srv.Start(); err != nil {
		return fmt.Errorf("starting the invite: %w", err)
	}
	defer srv.Close()

	fmt.Printf("On the other machine, run:\n\n  clowder join %s\n\nThe code works once, for %d minutes. Press Ctrl-C to cancel it.\n", srv.TailcatAddr(), int(inviteTTL.Minutes()))
	select {
	case err := <-joined:
		// Let the reply reach the joiner before the tunnel closes.
		time.Sleep(2 * time.Second)
		if errors.Is(err, errDeclined) {
			return errors.New("declined; nothing was added")
		}
		return err
	case <-time.After(inviteTTL):
		return errors.New("the invite code expired; run clowder invite again")
	}
}

// admit adds a joining machine's card to the group and returns the group. The
// card must be signed by the key its ID names, so a joiner can't take another
// machine's ID, and the ID must be new to the group. ask shows the person the
// joiner's name and fingerprint; only if they accept does the owner key
// certify the machine. admit returns the name the joiner takes, which join
// makes unique in the group in the same way.
func admit(msg message, owner ed25519.PrivateKey, ask func(name, fingerprint string) bool) (message, string, error) {
	card := msg.Cards[msg.ID]
	if card == nil {
		return message{}, "", errors.New("the card is incomplete")
	}
	b, err := card.body()
	if err != nil || b.ID != msg.ID || b.Addr == "" || len(b.ClientKeys) == 0 {
		return message{}, "", errors.New("the card is incomplete")
	}
	check := func(s *State) (again bool, err error) {
		switch {
		case msg.ID == s.ID():
			return false, errors.New("a machine can't join its own invite")
		case s.Removals[msg.ID].Sig != nil:
			return false, errors.New("this machine was removed from the group; run clowder reset on it, then join again")
		case msg.Grouped && msg.Person != s.Self.Owner:
			return false, errors.New("this machine is already in another group; run clowder reset on it first")
		case s.Cards[msg.ID] != nil:
			if msg.Person != s.Self.Owner {
				return false, errors.New("a machine with this ID is already in the group")
			}
			return true, nil // it joined before; send it the group again
		}
		return false, nil
	}
	st, err := read()
	if err != nil {
		return message{}, "", err
	}
	again, err := check(st)
	if err != nil {
		return message{}, "", err
	}
	if !again && !ask(b.Name, fingerprint(msg.ID)) {
		return message{}, "", errDeclined
	}
	st, err = update(func(s *State) error {
		again, err := check(s)
		if err != nil || again {
			return err
		}
		s.Cards[msg.ID] = &Card{Signed: card.Signed, Cert: certify(owner, msg.ID)}
		s.index()
		return nil
	})
	if err != nil {
		return message{}, "", err
	}
	reply := st.msg()
	reply.Person = st.Self.Owner
	return reply, st.uniqueName(msg.ID, b.Name), nil
}

// join adds this machine to the group behind an invite code.
func join(code string) error {
	code = strings.TrimSpace(code)
	if _, err := tailcat.ParseAddr(tailcat.Addr(code)); err != nil {
		return errors.New("that isn't an invite code; copy the whole code from clowder invite")
	}
	st, err := ensureUp()
	if err != nil {
		return err
	}
	grouped := len(st.Cards) > 1 || len(st.Removals) > 0
	fmt.Printf("This machine is %s, with fingerprint %s.\nAccept it on the inviting machine if it shows the same.\n", st.Me().Name, fingerprint(st.ID()))

	client := &tailcat.Client{Server: tailcat.Addr(code), Logf: tailcatLogf()}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := client.DialTCPPort(ctx, controlPort)
	if err != nil {
		return fmt.Errorf("couldn't reach the inviting machine; is clowder invite still waiting? (%v)", err)
	}
	defer c.Close()
	hello := message{Version: protocolVersion, ID: st.ID(), Cards: map[string]*Card{st.ID(): st.Cards[st.ID()]}, Person: st.Self.Owner, Grouped: grouped}
	reply, err := exchange(c, hello, joinTimeout)
	if err != nil {
		return err
	}

	st, err = update(func(s *State) error {
		mine := reply.Cards[s.ID()]
		person, err := parseID(reply.Person)
		if err != nil || mine == nil {
			return errors.New("the inviting machine sent an unusable reply")
		}
		if _, err := mine.verify(person); err != nil {
			return fmt.Errorf("the inviting machine sent an unusable certificate: %v", err)
		}
		if grouped && reply.Person != s.Self.Owner {
			return errors.New("this machine is already in a group; run clowder reset first to leave it")
		}
		s.Self.Owner, s.Self.Cert = reply.Person, mine.Cert
		s.touch()
		s.index()
		s.mergeMsg(reply)
		// The inviter reports the same name: it picks it from the same view.
		if name := s.uniqueName(s.ID(), s.Me().Name); name != s.Me().Name {
			s.Me().Name = name
			s.touch()
		}
		return nil
	})
	if err != nil {
		return err
	}
	inviter := "the"
	if m := st.Members[reply.ID]; m != nil {
		inviter = m.Name + "'s"
	}
	fmt.Fprintf(out, "Joined %s group as %s. It has %d machines. To leave it, run clowder reset.\n", inviter, st.Me().Name, len(st.peers())+1)
	return nil
}
