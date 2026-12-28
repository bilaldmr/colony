package agecrypt

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

// identity writes a post-quantum identity to a key file.
func identity(t *testing.T) (*age.HybridIdentity, string) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(f, []byte("# test key\n"+id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return id, f
}

func seal(t *testing.T, c *Crypt, plain string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := c.Seal(&buf)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, plain)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRoundTrip(t *testing.T) {
	id, keyFile := identity(t)
	_, otherKey := identity(t)
	other, _ := age.GenerateHybridIdentity()
	c, err := New([]string{id.Recipient().String(), other.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	if c.Ext() != ".age" {
		t.Errorf("ext %q", c.Ext())
	}
	sealed := seal(t, c, "tar bytes")
	if !bytes.HasPrefix(sealed, []byte(magic)) || bytes.Contains(sealed, []byte("tar bytes")) {
		t.Fatal("not an age file")
	}
	r, err := (&Crypt{}).Open(bytes.NewReader(sealed), keyFile) // opening needs no recipients
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "tar bytes" {
		t.Errorf("got %q", b)
	}
	if _, err := c.Open(bytes.NewReader(sealed), otherKey); err == nil || !strings.HasPrefix(err.Error(), "decrypt: ") {
		t.Errorf("wrong identity: %v", err)
	}
	if _, err := c.Open(bytes.NewReader(sealed), ""); err == nil || !strings.Contains(err.Error(), "--identity") {
		t.Errorf("no identity: %v", err)
	}
	if _, err := c.Open(bytes.NewReader(sealed), filepath.Join(t.TempDir(), "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing identity file: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad")
	os.WriteFile(bad, []byte("not a key\n"), 0o600)
	if _, err := c.Open(bytes.NewReader(sealed), bad); err == nil || !strings.HasPrefix(err.Error(), "identity "+bad) {
		t.Errorf("bad identity file: %v", err)
	}
}

func TestOpenPlain(t *testing.T) {
	for _, in := range []string{"", "short", "plain tar archive, longer than the magic"} {
		r, err := (&Crypt{}).Open(strings.NewReader(in), "")
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(r); string(b) != in {
			t.Errorf("got %q, want %q", b, in)
		}
	}
}

// An archive sealed to an X25519 key before post-quantum keys still opens.
func TestOpenClassic(t *testing.T) {
	id, _ := age.GenerateX25519Identity() //nolint:staticcheck // the old kind of key, on purpose
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, id.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "old archive")
	w.Close()
	f := filepath.Join(t.TempDir(), "old.key")
	os.WriteFile(f, []byte(id.String()+"\n"), 0o600)
	r, err := (&Crypt{}).Open(&buf, f)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "old archive" {
		t.Errorf("got %q", b)
	}
	// A colony set up with such a key still seals to it; init refuses it.
	c, err := New([]string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	seal(t, c, "x")
	if err := Check([]string{id.Recipient().String()}); err == nil || !strings.Contains(err.Error(), "age-keygen -pq") {
		t.Errorf("X25519 recipient accepted by init: %v", err)
	}
}

func TestNewAndCheck(t *testing.T) {
	id, _ := age.GenerateHybridIdentity()
	if err := Check(nil); !errors.Is(err, errNoRecipients) {
		t.Errorf("Check(nil) = %v", err)
	}
	if err := Check([]string{"age1bogus"}); err == nil || !strings.HasPrefix(err.Error(), "backup recipients (post-quantum") {
		t.Errorf("Check(bogus) = %v", err)
	}
	if err := Check([]string{id.Recipient().String()}); err != nil {
		t.Errorf("Check(valid) = %v", err)
	}
	if _, err := New([]string{"age1bogus"}); err == nil || !strings.HasPrefix(err.Error(), "backup recipients: ") {
		t.Errorf("New(bogus) = %v", err)
	}
	c, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Seal(io.Discard); !errors.Is(err, errNoRecipients) {
		t.Errorf("Seal without recipients = %v", err)
	}
}

func TestSealError(t *testing.T) {
	// age refuses an scrypt recipient next to others.
	s, err := age.NewScryptRecipient("pw")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := age.GenerateHybridIdentity()
	if _, err := (&Crypt{[]age.Recipient{s, id.Recipient()}}).Seal(io.Discard); err == nil {
		t.Error("want error")
	}
}
