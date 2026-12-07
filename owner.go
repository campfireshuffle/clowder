package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

// The owner key signs device certificates and removals. No machine stores
// it: invite and remove ask for it, and the first invite creates it and
// shows it once.

const ownerKeyPrefix = "owner:"

func newOwnerKey() ed25519.PrivateKey {
	_, k, _ := ed25519.GenerateKey(nil)
	return k
}

func formatOwnerKey(k ed25519.PrivateKey) string {
	return ownerKeyPrefix + base64.RawURLEncoding.EncodeToString(k.Seed())
}

func parseOwnerKey(s string) (ed25519.PrivateKey, error) {
	seed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(s), ownerKeyPrefix))
	if err != nil || len(seed) != ed25519.SeedSize || !strings.HasPrefix(strings.TrimSpace(s), ownerKeyPrefix) {
		return nil, errors.New("that isn't an owner key; it starts with owner:")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// fingerprint is a short form of a machine ID for people to compare.
func fingerprint(id string) string {
	sum := sha256.Sum256([]byte(id))
	s := base32.StdEncoding.EncodeToString(sum[:10])
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

// ownerInput reads the owner key and yes/no answers, from a terminal or, with
// --owner-key-stdin, one line each from stdin.
type ownerInput struct {
	r         *bufio.Reader
	fromStdin bool
}

func newOwnerInput(fromStdin bool) *ownerInput {
	return &ownerInput{r: bufio.NewReader(os.Stdin), fromStdin: fromStdin}
}

// key reads the owner key and checks that it is this group's.
func (in *ownerInput) key(st *State) (ed25519.PrivateKey, error) {
	if st.Self.Owner == "" {
		return nil, errors.New("this machine has no owner key yet; run clowder invite to make one")
	}
	var text string
	if in.fromStdin {
		line, err := in.r.ReadString('\n')
		if strings.TrimSpace(line) == "" {
			return nil, fmt.Errorf("no owner key on stdin (%v)", err)
		}
		text = line
	} else {
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return nil, errors.New("this needs your owner key; run it at a terminal, or pass --owner-key-stdin")
		}
		fmt.Print("Owner key: ")
		b, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			return nil, err
		}
		text = string(b)
	}
	k, err := parseOwnerKey(text)
	if err != nil {
		return nil, err
	}
	if keyID(pubOf(k)) != st.Self.Owner {
		return nil, errors.New("that isn't this group's owner key")
	}
	return k, nil
}

// confirm asks a yes/no question; anything but y or yes is no.
func (in *ownerInput) confirm(question string) bool {
	fmt.Fprint(out, question+" [y/N] ")
	line, _ := in.r.ReadString('\n')
	if in.fromStdin {
		fmt.Fprintln(out, strings.TrimSpace(line))
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
