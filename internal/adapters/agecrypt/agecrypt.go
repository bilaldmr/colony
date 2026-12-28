// Package agecrypt seals backup archives with age (age-encryption.org) to
// public keys only: the host never holds a key that can open them. init takes
// post-quantum keys only (age1pq1..., ML-KEM-768 + X25519): backups live
// long, and a copy taken today must not open once quantum computers can break
// X25519. A colony set up with X25519 keys keeps working until init replaces them.
package agecrypt

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"

	"filippo.io/age"

	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// magic starts every age file.
const magic = "age-encryption.org/v1"

// Crypt seals to recipients. Satisfies backup.Crypt.
type Crypt struct{ recipients []age.Recipient }

var errNoRecipients = errors.New("no backup recipients: run colony init --backup-recipient age1pq1... (the public key of age-keygen -pq, kept off this host)")

// New parses age public keys (age1pq1..., or age1... from before). Without
// any, Seal fails and Open still works.
func New(recipients []string) (*Crypt, error) {
	if len(recipients) == 0 {
		return &Crypt{}, nil
	}
	rs, err := age.ParseRecipients(join(recipients)) //nolint:staticcheck // X25519 keys of existing colonies; Check refuses new ones
	if err != nil {
		return nil, errs.Wrap("backup recipients", err)
	}
	return &Crypt{rs}, nil
}

// Check validates recipients for init: at least one, all post-quantum.
func Check(recipients []string) error {
	if len(recipients) == 0 {
		return errNoRecipients
	}
	_, err := age.ParsePostQuantumRecipients(join(recipients))
	return errs.Wrap("backup recipients (post-quantum age1pq1... keys, from age-keygen -pq)", err)
}

func join(recipients []string) io.Reader { return strings.NewReader(strings.Join(recipients, "\n")) }

func (c *Crypt) Ext() string { return ".age" }

func (c *Crypt) Seal(w io.Writer) (io.WriteCloser, error) {
	if len(c.recipients) == 0 {
		return nil, errNoRecipients
	}
	return age.Encrypt(w, c.recipients...)
}

// Open returns r decrypted with the identities in identityFile when r is an
// age file, and r itself otherwise (archives from before encryption).
func (c *Crypt) Open(r io.Reader, identityFile string) (io.Reader, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(len(magic))
	if !bytes.Equal(head, []byte(magic)) {
		return br, nil
	}
	if identityFile == "" {
		return nil, errors.New("the archive is encrypted: pass --identity with the age identity file of a backup recipient")
	}
	f, err := os.Open(identityFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ids, err := age.ParseIdentities(f)
	if err != nil {
		return nil, errs.Wrap("identity "+identityFile, err)
	}
	out, err := age.Decrypt(br, ids...)
	return out, errs.Wrap("decrypt", err)
}
