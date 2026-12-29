package node

import (
	"bytes"
	"errors"
	"io"

	"filippo.io/age"
)

var errSeal = errors.New("cannot open the encrypted keys. Check the network age identity")

// Seal encrypts keys with the network's own identity, which only its machines have.
func (n *Node) Seal(plain []byte) ([]byte, error) {
	id, e := age.ParseX25519Identity(n.Vault)
	if e != nil {
		return nil, errSeal
	}
	var b bytes.Buffer
	w, e := age.Encrypt(&b, id.Recipient())
	if e != nil {
		return nil, errSeal
	}
	if _, e = w.Write(plain); e != nil || w.Close() != nil {
		return nil, errSeal
	}
	return b.Bytes(), nil
}

func (n *Node) Unseal(b []byte) ([]byte, error) {
	id, e := age.ParseX25519Identity(n.Vault)
	if e != nil {
		return nil, errSeal
	}
	r, e := age.Decrypt(bytes.NewReader(b), id)
	if e != nil {
		return nil, errSeal
	}
	plain, e := io.ReadAll(io.LimitReader(r, 16<<20))
	if e != nil {
		return nil, errSeal
	}
	return plain, nil
}
