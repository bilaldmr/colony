package azstore

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Azurite's well-known development account.
const (
	account = "devstoreaccount1"
	key     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
)

// newStore connects to the test server (make testdb-up) with a fresh container.
func newStore(t *testing.T, prefix string) (*Store, kernel.BackupAzure) {
	t.Helper()
	ep := os.Getenv("COLONY_TEST_AZURE_ENDPOINT")
	if ep == "" {
		t.Skip("COLONY_TEST_AZURE_ENDPOINT not set (make testdb-up)")
	}
	t.Setenv("AZURE_STORAGE_KEY", key)
	cfg := kernel.BackupAzure{Account: account, Container: "colony-" + kernel.RandomHex(6), Prefix: prefix, Endpoint: ep}
	s, err := New(cfg, filepath.Join(t.TempDir(), "none"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := containerOf(t, s).Create(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	return s, cfg
}

// containerOf is a container client for the test's setup and checks.
func containerOf(t *testing.T, s *Store) *container.Client {
	t.Helper()
	cred, _ := container.NewSharedKeyCredential(account, os.Getenv("AZURE_STORAGE_KEY"))
	c, err := container.NewClientWithSharedKeyCredential(s.url.String(), cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func readAll(t *testing.T, s *Store, ref string) string {
	t.Helper()
	rc, err := s.OpenArchive(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func names(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	p := containerOf(t, s).NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Include: container.ListBlobsInclude{UncommittedBlobs: true}})
	for p.More() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range page.Segment.BlobItems {
			out = append(out, *b.Name)
		}
	}
	return out
}

func TestNewChecksConfig(t *testing.T) {
	t.Setenv("AZURE_STORAGE_KEY", "")
	for _, c := range []kernel.BackupAzure{
		{Container: "c"},
		{Account: "a"},
		{Account: "a", Container: "c", Endpoint: "ftp://host"},
		{Account: "a", Container: "c", Endpoint: "://x"},
		{Account: "a", Container: "c", Endpoint: "https://"},
		{Account: "a", Container: "c/d"},
		{Account: "a", Container: ".."},
	} {
		if _, err := New(c, ""); err == nil {
			t.Errorf("New(%+v): want error", c)
		}
	}
	// A key that is not base64 is refused.
	kf := filepath.Join(t.TempDir(), "azure_key")
	os.WriteFile(kf, []byte("not base64!\n"), 0o400)
	if _, err := New(kernel.BackupAzure{Account: "a", Container: "c"}, kf); err == nil || !strings.Contains(err.Error(), "backup_azure credentials") {
		t.Errorf("bad key: %v", err)
	}
	// Without a key: the managed identity, which fails only when used.
	s, err := New(kernel.BackupAzure{Account: "acct", Container: "c"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.url.String() != "https://acct.blob.core.windows.net/c" {
		t.Errorf("default endpoint: %s", s.url)
	}
	// Its blob clients are built without a network call (a token is fetched
	// only on use, which off Azure retries for minutes).
	if c, err := s.blob(s.url.JoinPath("x").String()); err != nil || c.URL() != "https://acct.blob.core.windows.net/c/x" {
		t.Errorf("managed identity client: %v", err)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	s, cfg := newStore(t, "/prod/")
	var refs []string
	for range 3 {
		a, err := s.NewArchive("shop", "20260102T030405Z", ".age")
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(a, "archive ")
		io.WriteString(a, "body")
		ref, err := a.Commit()
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Discard(); err != nil { // a no-op once committed
			t.Error(err)
		}
		if _, err := a.Commit(); err == nil {
			t.Error("second Commit: want error")
		}
		refs = append(refs, ref)
	}
	base := "azblob://" + cfg.Container + "/prod/shop/20260102T030405Z"
	want := []string{base + ".tar.gz.age", base + "-1.tar.gz.age", base + "-2.tar.gz.age"}
	if strings.Join(refs, " ") != strings.Join(want, " ") {
		t.Errorf("refs %v\nwant %v", refs, want)
	}
	if got := readAll(t, s, refs[0]); got != "archive body" {
		t.Errorf("read back %q", got)
	}
}

// An archive larger than a block goes up as several blocks.
func TestArchiveBlocks(t *testing.T) {
	s, _ := newStore(t, "")
	data := make([]byte, blockSize+1<<20)
	rand.Read(data)
	a, err := s.NewArchive("big", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(a, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	ref, err := a.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, s, ref); got != string(data) {
		t.Errorf("read back %d bytes, want %d", len(got), len(data))
	}
}

// A discarded archive, small or past its first block, leaves nothing.
func TestArchiveDiscard(t *testing.T) {
	s, _ := newStore(t, "")
	for _, n := range []int{4, blockSize + 1} {
		a, err := s.NewArchive("shop", "x", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Write(make([]byte, n)); err != nil {
			t.Fatal(err)
		}
		if err := a.Discard(); err != nil {
			t.Fatal(err)
		}
		if err := a.Discard(); err != nil {
			t.Error(err)
		}
		if _, err := a.Commit(); err == nil {
			t.Error("Commit after Discard: want error")
		}
		if _, err := a.Write([]byte("x")); err == nil {
			t.Error("Write after Discard: want error")
		}
	}
	if got := names(t, s); len(got) != 0 {
		t.Errorf("left in the container: %v", got)
	}
}

func TestArchiveErrors(t *testing.T) {
	s, cfg := newStore(t, "")
	ctx := t.Context()
	// The uploads fail: the container is gone by the time they start.
	a, err := s.NewArchive("shop", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.NewArchive("shop", "y", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := containerOf(t, s).Delete(ctx, nil); err != nil {
		t.Fatal(err)
	}
	io.WriteString(a, "x")
	if _, err := a.Commit(); err == nil || !strings.HasPrefix(err.Error(), "upload azblob://") || !strings.HasSuffix(err.Error(), ": ContainerNotFound (HTTP 404)") {
		t.Errorf("upload: %v", err)
	}
	// One whose blocks failed: Discard still ends it cleanly.
	b.Write(make([]byte, blockSize*(concurrency+1)))
	if err := b.Discard(); err != nil {
		t.Errorf("discard after a failed upload: %v", err)
	}
	// Wrong key: refused before anything is written.
	t.Setenv("AZURE_STORAGE_KEY", strings.Repeat("A", 86)+"==")
	bad, err := New(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.NewArchive("shop", "z", ""); err == nil || err.Error() != "backup container "+cfg.Container+": AuthorizationFailure (HTTP 403)" {
		t.Errorf("wrong key: %v", err)
	}
}

func TestOpenArchiveErrors(t *testing.T) {
	s, cfg := newStore(t, "")
	for _, ref := range []string{"azblob://other/x", "azblob://" + cfg.Container + "/", "s3://b/x"} {
		if _, err := s.OpenArchive(ref); err == nil || !strings.Contains(err.Error(), "not in the backup container") {
			t.Errorf("%s: %v", ref, err)
		}
	}
	for _, name := range []string{"../other/x", "a//b", "a/./b"} {
		if _, err := s.OpenArchive("azblob://" + cfg.Container + "/" + name); err == nil || !strings.Contains(err.Error(), "invalid blob name") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if c, err := s.client("site/a b%.tar.gz"); err != nil || !strings.HasSuffix(c.URL(), "/site/a%20b%25.tar.gz") {
		t.Errorf("escaped name: %v", err)
	}
	if _, err := s.OpenArchive("azblob://" + cfg.Container + "/missing"); err == nil || err.Error() != "BlobNotFound (HTTP 404)" {
		t.Errorf("missing: %v", err)
	}
}

// The key file comes before the environment.
func TestKeyFile(t *testing.T) {
	_, cfg := newStore(t, "")
	kf := filepath.Join(t.TempDir(), "azure_key")
	if err := os.WriteFile(kf, []byte(key+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AZURE_STORAGE_KEY", strings.Repeat("A", 86)+"==") // wrong: must not be used
	s, err := New(cfg, kf)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.NewArchive("shop", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestShort(t *testing.T) {
	if got := short(io.ErrUnexpectedEOF); got != "unexpected EOF" {
		t.Errorf("non-Azure error: %q", got)
	}
}
