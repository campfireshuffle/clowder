package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// Signed is a record and its signature. Body holds the exact bytes that were
// signed, so a machine that doesn't understand every field still passes the
// record on intact and it still verifies.
type Signed struct {
	Body []byte `json:"body"`
	Sig  []byte `json:"sig"`
}

// Card is one machine's card, signed by that machine, with the device
// certificate that says which person it belongs to.
type Card struct {
	Signed
	Cert Signed `json:"cert"`
}

// cardBody is what a machine says about itself. ID is the machine's public
// signing key, so nobody else can sign a card for it.
type cardBody struct {
	ID         string               `json:"id"`
	Seq        uint64               `json:"seq"`
	Name       string               `json:"name"`
	Addr       tailcat.Addr         `json:"addr"`
	ClientKeys []key.NodePublic     `json:"clientKeys"`
	Shares     map[string]cardShare `json:"shares,omitempty"`
}

type cardShare struct {
	Port  uint16 `json:"port"`
	Proto string `json:"proto"`
	// Access lists who may use the share. "owner" means the owner's
	// machines, which is all this version grants.
	Access []string `json:"access"`
}

// certBody says that a machine belongs to a person. The owner key signs it.
type certBody struct {
	Person  string `json:"person"`
	Machine string `json:"machine"`
}

// removalBody says a machine is out of the group for good. The owner key
// signs it.
type removalBody struct {
	Removed string `json:"removed"`
}

// Each kind of record is signed under its own prefix, so one can't pass for
// another.
func signed(kind string, body []byte) []byte {
	return append([]byte("clowder "+kind+"\n"), body...)
}

func sign(priv ed25519.PrivateKey, kind string, v any) Signed {
	body, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return Signed{Body: body, Sig: ed25519.Sign(priv, signed(kind, body))}
}

// open checks that s was signed by pub and decodes its body into v.
func (s Signed) open(pub ed25519.PublicKey, kind string, v any) error {
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, signed(kind, s.Body), s.Sig) {
		return errors.New("bad signature")
	}
	return json.Unmarshal(s.Body, v)
}

func keyID(pub ed25519.PublicKey) string { return base64.RawURLEncoding.EncodeToString(pub) }

func parseID(id string) (ed25519.PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%q is not a key", id)
	}
	return ed25519.PublicKey(b), nil
}

func pubOf(priv ed25519.PrivateKey) ed25519.PublicKey { return priv.Public().(ed25519.PublicKey) }

// body checks the machine's own signature and returns what the card says.
// It doesn't check the certificate.
func (c *Card) body() (*cardBody, error) {
	var b cardBody
	if err := json.Unmarshal(c.Body, &b); err != nil {
		return nil, err
	}
	pub, err := parseID(b.ID)
	if err != nil {
		return nil, err
	}
	if err := c.open(pub, "card", &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// verify returns what the card says if the machine signed it and person
// certified the machine.
func (c *Card) verify(person ed25519.PublicKey) (*cardBody, error) {
	b, err := c.body()
	if err != nil {
		return nil, err
	}
	var cert certBody
	if err := c.Cert.open(person, "cert", &cert); err != nil {
		return nil, fmt.Errorf("certificate: %w", err)
	}
	if cert.Person != keyID(person) || cert.Machine != b.ID {
		return nil, errors.New("the certificate is for another machine")
	}
	return b, nil
}

func certify(person ed25519.PrivateKey, machine string) Signed {
	return sign(person, "cert", certBody{Person: keyID(pubOf(person)), Machine: machine})
}

func removal(person ed25519.PrivateKey, machine string) Signed {
	return sign(person, "removal", removalBody{Removed: machine})
}

// removedBy returns the machine a removal record removes, if person signed it.
func removedBy(r Signed, person ed25519.PublicKey) (string, bool) {
	var b removalBody
	if r.open(person, "removal", &b) != nil || b.Removed == "" {
		return "", false
	}
	return b.Removed, true
}
