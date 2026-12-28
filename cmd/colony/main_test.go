package main

import (
	"bytes"
	"encoding/pem"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/adapters/localfs"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/spf13/cobra"
)

// missingConfig points cfgPath at a config that does not exist.
func missingConfig(t *testing.T) string {
	t.Helper()
	old := cfgPath
	p := filepath.Join(t.TempDir(), "config.yaml")
	cfgPath = p
	t.Cleanup(func() { cfgPath = old })
	return p
}

// run executes args on a fresh agent-side tree and returns stdout, stderr, code.
func run(t *testing.T, stdin string, args ...string) (string, string, int) {
	t.Helper()
	root := newRootCmd(false)
	var out, errb bytes.Buffer
	root.SetArgs(args)
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&out)
	root.SetErr(&errb)
	code := execute(t.Context(), root, &errb)
	return out.String(), errb.String(), code
}

func TestExecute(t *testing.T) {
	mk := func(err error) *cobra.Command {
		return &cobra.Command{
			Use: "x", SilenceUsage: true, SilenceErrors: true,
			RunE: func(*cobra.Command, []string) error { return err },
		}
	}
	for _, tc := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"ok", nil, 0, ""},
		{"exit code", exitCode(42), 42, ""},
		{"wrapped exit code", errors.Join(errors.New("ctx"), exitCode(7)), 7, ""},
		{"error", errors.New("boom"), 1, "Error: boom\n"},
	} {
		var b bytes.Buffer
		if code := execute(t.Context(), mk(tc.err), &b); code != tc.code || b.String() != tc.msg {
			t.Errorf("%s: code %d stderr %q", tc.name, code, b.String())
		}
	}
	if exitCode(3).Error() != "exit status 3" {
		t.Error("exitCode text")
	}
}

func TestNewRootCmdLocal(t *testing.T) {
	old := cfgPath
	t.Cleanup(func() { cfgPath = old })
	names := func(c *cobra.Command) map[string]bool {
		m := map[string]bool{}
		for _, s := range c.Commands() {
			m[s.Name()] = true
		}
		return m
	}
	remote, local := newRootCmd(false), newRootCmd(true)
	for _, n := range []string{"init", "agent"} {
		if names(remote)[n] || !names(local)[n] {
			t.Errorf("%s: remote %v local %v", n, names(remote)[n], names(local)[n])
		}
	}
	for _, n := range []string{"version", "codebase", "site", "domain", "deploy", "drush", "wp", "app", "backup", "restore", "secret"} {
		if !names(remote)[n] || !names(local)[n] {
			t.Errorf("%s missing from a tree", n)
		}
	}
	if remote.PersistentFlags().Lookup("config") != nil {
		t.Error("the agent's tree must not accept --config")
	}
	if local.PersistentFlags().Lookup("config") == nil {
		t.Error("local tree has --config")
	}
}

func TestVersion(t *testing.T) {
	out, _, code := run(t, "", "version")
	if code != 0 || out != version+"\n" {
		t.Errorf("code %d out %q", code, out)
	}
}

func TestConfigFlagSetsCfgPath(t *testing.T) {
	old := cfgPath
	t.Cleanup(func() { cfgPath = old })
	root := newRootCmd(true)
	root.SetArgs([]string{"--config", "/x/c.yaml", "version"})
	root.SetOut(&bytes.Buffer{})
	if code := execute(t.Context(), root, &bytes.Buffer{}); code != 0 || cfgPath != "/x/c.yaml" {
		t.Errorf("code %d cfgPath %q", code, cfgPath)
	}
}

func TestArgumentValidation(t *testing.T) {
	missingConfig(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"codebase", "add"}, "accepts 1 arg"},
		{[]string{"codebase", "add", "x"}, `"image" not set`},
		{[]string{"codebase", "list", "x"}, "unknown command"},
		{[]string{"codebase", "remove"}, "accepts 1 arg"},
		{[]string{"site", "create"}, "accepts 1 arg"},
		{[]string{"site", "list", "x"}, "unknown command"},
		{[]string{"site", "info"}, "accepts 1 arg"},
		{[]string{"site", "delete"}, "accepts 1 arg"},
		{[]string{"site", "copy", "a"}, "accepts 2 arg"},
		{[]string{"domain", "add", "s"}, "accepts 2 arg"},
		{[]string{"domain", "remove"}, "accepts 1 arg"},
		{[]string{"domain", "list", "a", "b"}, "accepts at most 1"},
		{[]string{"deploy", "cb"}, `"image" not set`},
		{[]string{"deploy"}, "accepts 1 arg"},
		{[]string{"drush", "site"}, "requires at least 2"},
		{[]string{"wp", "site"}, "requires at least 2"},
		{[]string{"backup"}, "give one site or --all"},
		{[]string{"backup", "s", "--all"}, "give one site or --all"},
		{[]string{"backup", "a", "b"}, "give one site or --all"},
		{[]string{"restore", "s"}, "accepts 2 arg"},
		{[]string{"secret", "set", "N"}, "at least one of the flags"},
		{[]string{"secret", "set", "N", "--site", "a", "--codebase", "b"}, "none of the others can be"},
		{[]string{"secret", "rm", "N"}, "at least one of the flags"},
		{[]string{"secret", "rm"}, "accepts 1 arg"},
		{[]string{"secret", "list", "x"}, "unknown command"},
		{[]string{"site", "delete", "foo"}, "aborted: name did not match"},
	} {
		_, stderr, code := run(t, "", tc.args...)
		if code != 1 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: code %d stderr %q, want %q", tc.args, code, stderr, tc.want)
		}
		if strings.Contains(stderr, "colony init first") {
			t.Errorf("%v: reached openApp", tc.args)
		}
	}
}

func TestValidCommandsReachOpenApp(t *testing.T) {
	missingConfig(t)
	for _, args := range [][]string{
		{"codebase", "add", "x", "--image", "i"},
		{"codebase", "list"},
		{"codebase", "remove", "x"},
		{"site", "create", "s", "--codebase", "c", "--profile", "minimal", "--existing-config"},
		{"site", "list"},
		{"site", "info", "s"},
		{"site", "delete", "s", "--yes"},
		{"site", "delete", "s", "--yes", "--no-backup"},
		{"site", "copy", "s", "t", "--codebase", "stage"},
		{"domain", "add", "s", "h.example"},
		{"domain", "remove", "h.example"},
		{"domain", "move", "h.example", "s"},
		{"domain", "list"},
		{"domain", "list", "s"},
		{"deploy", "cb", "--image", "i", "--batch", "2", "--maintenance", "--skip-config"},
		{"drush", "s", "--", "status"},
		{"wp", "s", "--", "option", "get", "home"},
		{"app", "s", "--", "migrate"},
		{"codebase", "add", "c", "--image", "i", "--runtime", "wordpress"},
		{"backup", "s"},
		{"backup", "--all"},
		{"restore", "s", "f.age", "--as", "n", "--identity", "id.txt"},
		{"secret", "set", "N", "--site", "s"},
		{"secret", "set", "N", "--codebase", "c"},
		{"secret", "rm", "N", "--site", "s"},
		{"secret", "list"},
		{"secret", "list", "--codebase", "c"},
	} {
		_, stderr, code := run(t, "", args...)
		if code != 1 || !strings.Contains(stderr, "(run colony init first?)") {
			t.Errorf("%v: code %d stderr %q", args, code, stderr)
		}
	}
}

func TestSiteDeleteConfirmation(t *testing.T) {
	missingConfig(t)
	_, stderr, code := run(t, "foo\r\n", "site", "delete", "foo")
	if code != 1 || !strings.Contains(stderr, "Type the name to confirm") || !strings.Contains(stderr, "colony init first") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
	_, stderr, _ = run(t, "foo", "site", "delete", "foo") // EOF without newline still matches
	if !strings.Contains(stderr, "colony init first") {
		t.Errorf("stderr %q", stderr)
	}
}

func TestSecretSetStdin(t *testing.T) {
	missingConfig(t)
	// larger than the Swarm secret limit: refused before anything else
	_, stderr, code := run(t, strings.Repeat("a", 500<<10+1), "secret", "set", "N", "--site", "s")
	if code != 1 || !strings.Contains(stderr, "larger than 500 KiB") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
	// exactly the limit is accepted and goes on to openApp
	_, stderr, _ = run(t, strings.Repeat("a", 500<<10), "secret", "set", "N", "--site", "s")
	if !strings.Contains(stderr, "colony init first") {
		t.Errorf("stderr %q", stderr)
	}
	// a terminal on stdin gets a hint
	tty, err := os.Open(os.DevNull) // a character device, like a terminal
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	root := newRootCmd(false)
	var errb bytes.Buffer
	root.SetArgs([]string{"secret", "set", "N", "--site", "s"})
	root.SetIn(tty)
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&errb)
	execute(t.Context(), root, &errb)
	if !strings.Contains(errb.String(), "end with Ctrl-D") {
		t.Errorf("stderr %q", errb.String())
	}
	// a read error is reported
	root = newRootCmd(false)
	errb.Reset()
	root.SetArgs([]string{"secret", "set", "N", "--site", "s"})
	root.SetIn(errReader{})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&errb)
	if code := execute(t.Context(), root, &errb); code != 1 || !strings.Contains(errb.String(), "read failed") {
		t.Errorf("code %d stderr %q", code, errb.String())
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestOpenAppConfigErrors(t *testing.T) {
	cfg := missingConfig(t)
	if _, _, err := openApp(); err == nil || !strings.Contains(err.Error(), "run colony init first") {
		t.Errorf("missing config: %v", err)
	}
	// config present, root password file missing
	if err := kernel.SaveConfig(cfg, kernel.Config{DataDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openApp(); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing db_root: %v", err)
	}
	// unreadable by a non-root user
	pw := filepath.Join(filepath.Dir(cfg), "db_root")
	if err := os.WriteFile(pw, []byte("pw\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if _, err := readRootPW(); err == nil || !strings.Contains(err.Error(), "must run as root") {
			t.Errorf("unreadable db_root: %v", err)
		}
	}
	if err := os.Chmod(pw, 0o400); err != nil {
		t.Fatal(err)
	}
	if got, err := readRootPW(); err != nil || got != "pw" {
		t.Errorf("readRootPW = %q, %v", got, err)
	}
	if rootPWPath() != pw {
		t.Errorf("rootPWPath = %q", rootPWPath())
	}
	// the database does not answer on its socket: migration fails and the store is closed
	if _, _, err := openApp(); err == nil {
		t.Error("no database: want error")
	}
}

func TestWire(t *testing.T) {
	cfg := kernel.Config{DB: kernel.DBMariaDB, DataDir: t.TempDir()}
	a, err := wire(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.codebases == nil || a.sites == nil || a.deploys == nil || a.backups == nil || a.routes == nil || a.secrets == nil {
		t.Errorf("a module is not wired: %+v", a)
	}
	cfg.BackupRecipients = []string{"not an age key"}
	if _, err := wire(cfg, nil, nil); err == nil {
		t.Error("bad backup recipient: want error")
	}
}

func TestBackupStorage(t *testing.T) {
	files := localfs.New(t.TempDir())
	cases := []struct {
		cfg    kernel.Config
		scheme string
	}{
		{kernel.Config{}, ""},
		{kernel.Config{BackupS3: kernel.BackupS3{Endpoint: "https://s3.example.com", Bucket: "b"}}, "s3://"},
		{kernel.Config{BackupAzure: kernel.BackupAzure{Account: "acct", Container: "c"}}, "azblob://"},
	}
	for _, c := range cases {
		st, err := backupStorage(c.cfg, files)
		if err != nil {
			t.Fatal(err)
		}
		r, remote := st.(remoteArchives)
		if remote != (c.scheme != "") || remote && r.scheme != c.scheme {
			t.Errorf("%+v: %T %q", c.cfg, st, r.scheme)
		}
	}
	both := kernel.Config{BackupS3: cases[1].cfg.BackupS3, BackupAzure: cases[2].cfg.BackupAzure}
	if _, err := backupStorage(both, files); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("both: %v", err)
	}
	if _, err := backupStorage(kernel.Config{BackupAzure: kernel.BackupAzure{Account: "a"}}, files); err == nil {
		t.Error("invalid azure config: want error")
	}

	// A reference with the scheme goes to the remote store; a path to the disk.
	r := remoteArchives{Storage: files, remote: fakeArchives{}, scheme: "azblob://"}
	if _, err := r.OpenArchive("azblob://c/x"); err == nil || err.Error() != "remote azblob://c/x" {
		t.Errorf("remote ref: %v", err)
	}
	if _, err := r.NewArchive("s", "t", ""); err == nil || err.Error() != "remote new" {
		t.Errorf("new: %v", err)
	}
	if _, err := r.OpenArchive(filepath.Join(t.TempDir(), "missing.tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("local path: %v", err)
	}
}

type fakeArchives struct{}

func (fakeArchives) NewArchive(string, string, string) (kernel.ArchiveWriter, error) {
	return nil, errors.New("remote new")
}

func (fakeArchives) OpenArchive(ref string) (io.ReadCloser, error) {
	return nil, errors.New("remote " + ref)
}

// With RDS IAM, the registry and the orchestrator sign in with tokens; no
// db_root is read.
func TestTokenSignIn(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	srv := httptest.NewTLSServer(nil) // for a real certificate
	srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644)
	cfg := kernel.Config{DB: kernel.DBPostgres, DBExternal: kernel.DBExternal{
		Host: "colony.abc.eu-west-1.rds.amazonaws.com", User: "colony_admin", CAFile: ca, Auth: kernel.DBAuthAWSIAM,
	}}
	s, err := openStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if tok, err := dbPassword(cfg.Database()); tok == nil || err != nil {
		t.Errorf("dbPassword = %v, %v", tok != nil, err)
	}
	if tok, err := dbPassword(kernel.Config{DB: kernel.DBPostgres}.Database()); tok != nil || err != nil {
		t.Errorf("password sign-in: %v, %v", tok != nil, err)
	}
	cfg.DBExternal.Host = "db.internal" // no region
	if _, err := openStore(cfg); err == nil || !strings.Contains(err.Error(), "AWS_REGION") {
		t.Errorf("openStore without a region: %v", err)
	}
	if _, err := newOrchestrator(cfg); err == nil || !strings.Contains(err.Error(), "AWS_REGION") {
		t.Errorf("newOrchestrator without a region: %v", err)
	}
}
