package s3store

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/bilaldmr/colony/internal/kernel"
)

// newStore connects to the test server (make testdb-up) with a fresh bucket.
func newStore(t *testing.T, prefix string) (*Store, kernel.BackupS3) {
	t.Helper()
	ep := os.Getenv("COLONY_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("COLONY_TEST_S3_ENDPOINT not set (make testdb-up)")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", os.Getenv("COLONY_TEST_S3_KEY"))
	t.Setenv("AWS_SECRET_ACCESS_KEY", os.Getenv("COLONY_TEST_S3_SECRET"))
	cfg := kernel.BackupS3{Endpoint: ep, Bucket: "colony-" + strings.ToLower(kernel.RandomHex(6)), Prefix: prefix}
	s, err := New(cfg, filepath.Join(t.TempDir(), "none"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.cli.MakeBucket(t.Context(), cfg.Bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	return s, cfg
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

func TestNewChecksConfig(t *testing.T) {
	for _, c := range []kernel.BackupS3{
		{Endpoint: "://x", Bucket: "b"},
		{Endpoint: "ftp://host", Bucket: "b"},
		{Endpoint: "https://", Bucket: "b"},
		{Endpoint: "https://host/bucket", Bucket: "b"},
		{Endpoint: "https://host"},
		{Endpoint: "https://-bad-host-:9000", Bucket: "b"}, // refused by the client
	} {
		if _, err := New(c, ""); err == nil {
			t.Errorf("New(%+v): want error", c)
		}
	}
	if _, err := New(kernel.BackupS3{Endpoint: "https://s3.example.com/", Bucket: "b", Region: "eu"}, ""); err != nil {
		t.Errorf("trailing slash: %v", err)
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
	base := "s3://" + cfg.Bucket + "/prod/shop/20260102T030405Z"
	want := []string{base + ".tar.gz.age", base + "-1.tar.gz.age", base + "-2.tar.gz.age"}
	if strings.Join(refs, " ") != strings.Join(want, " ") {
		t.Errorf("refs %v\nwant %v", refs, want)
	}
	if got := readAll(t, s, refs[0]); got != "archive body" {
		t.Errorf("read back %q", got)
	}
}

// An archive larger than a part goes up as a multipart upload.
func TestArchiveMultipart(t *testing.T) {
	s, _ := newStore(t, "")
	data := make([]byte, partSize+1<<20)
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

func TestArchiveDiscard(t *testing.T) {
	s, cfg := newStore(t, "")
	a, err := s.NewArchive("shop", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(a, "half")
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
	for o := range s.cli.ListObjects(t.Context(), cfg.Bucket, minio.ListObjectsOptions{Recursive: true}) {
		t.Errorf("left in the bucket: %s %v", o.Key, o.Err)
	}
}

func TestArchiveErrors(t *testing.T) {
	s, cfg := newStore(t, "")
	// The uploads fail: the bucket is gone by the time they start.
	a, err := s.NewArchive("shop", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.NewArchive("shop", "y", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.cli.RemoveBucket(t.Context(), cfg.Bucket); err != nil {
		t.Fatal(err)
	}
	// The S3 server under load may still report the bucket for a moment.
	for range 100 {
		if ok, _ := s.cli.BucketExists(t.Context(), cfg.Bucket); !ok {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	io.WriteString(a, "x")
	if _, err := a.Commit(); err == nil || !strings.HasPrefix(err.Error(), "upload s3://") {
		t.Errorf("upload: %v", err)
	}
	// One that failed while being written: Discard reports it.
	if _, err := b.Write(make([]byte, partSize+1)); err == nil {
		t.Error("write into a missing bucket: want error")
	}
	if err := b.Discard(); minio.ToErrorResponse(err).Code != minio.NoSuchBucket {
		t.Errorf("discard after a failed upload: %v", err)
	}
	// A missing bucket is reported before anything is written.
	if _, err := s.NewArchive("shop", "z", ""); err == nil || !strings.HasPrefix(err.Error(), "backup bucket "+cfg.Bucket) {
		t.Errorf("missing bucket: %v", err)
	}

	// Wrong credentials: refused before anything is written.
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wrong")
	bad, err := New(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.NewArchive("shop", "x", ""); err == nil || !strings.HasPrefix(err.Error(), "backup bucket "+cfg.Bucket) {
		t.Errorf("wrong credentials: %v", err)
	}
}

func TestOpenArchiveErrors(t *testing.T) {
	s, cfg := newStore(t, "")
	if _, err := s.OpenArchive("s3://other/x"); err == nil || !strings.Contains(err.Error(), "not in the backup bucket") {
		t.Errorf("other bucket: %v", err)
	}
	if _, err := s.OpenArchive("s3://" + cfg.Bucket + "/"); err == nil {
		t.Error("empty key: want error")
	}
	_, err := s.OpenArchive("s3://" + cfg.Bucket + "/missing")
	if minio.ToErrorResponse(err).Code != minio.NoSuchKey {
		t.Errorf("missing: %v", err)
	}
}

// Credentials from the file come first.
func TestCredentialsFile(t *testing.T) {
	_, cfg := newStore(t, "")
	f := filepath.Join(t.TempDir(), "s3_credentials")
	body := "[default]\naws_access_key_id = " + os.Getenv("COLONY_TEST_S3_KEY") + "\naws_secret_access_key = " + os.Getenv("COLONY_TEST_S3_SECRET") + "\n"
	if err := os.WriteFile(f, []byte(body), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	s, err := New(cfg, f)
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

// Discarding a multipart upload aborts it: no parts are left to pay for.
func TestDiscardMultipart(t *testing.T) {
	s, cfg := newStore(t, "")
	a, err := s.NewArchive("big", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write(make([]byte, partSize+1)); err != nil { // the first part is on its way
		t.Fatal(err)
	}
	if err := a.Discard(); err != nil {
		t.Fatal(err)
	}
	for u := range s.cli.ListIncompleteUploads(t.Context(), cfg.Bucket, "", true) {
		t.Errorf("incomplete upload left: %s %v", u.Key, u.Err)
	}
	for o := range s.cli.ListObjects(t.Context(), cfg.Bucket, minio.ListObjectsOptions{Recursive: true}) {
		t.Errorf("left in the bucket: %s %v", o.Key, o.Err)
	}
}
