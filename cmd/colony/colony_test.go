package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"filippo.io/age"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
	"github.com/bilaldmr/colony/internal/secret"
	"github.com/bilaldmr/colony/internal/site"
)

var errBoom = errors.New("boom")

// fakeOrch fills hostOrchestrator in memory. DB jobs that dump write a
// complete dump where adapters/dbdump expects it.
type fakeOrch struct {
	mu      sync.Mutex
	dataDir string
	fail    map[string]error // by method
	exit    int              // of Run
	secrets map[string][]byte
	apps    []secret.Secret
	specs   map[string]codebase.Spec
	runs    []string
	n       int
}

func newFakeOrch(dataDir string) *fakeOrch {
	return &fakeOrch{dataDir: dataDir, fail: map[string]error{}, secrets: map[string][]byte{}, specs: map[string]codebase.Spec{}}
}

func (f *fakeOrch) err(m string) error { f.mu.Lock(); defer f.mu.Unlock(); return f.fail[m] }

func (f *fakeOrch) EnsureSwarm(context.Context) error           { return f.err("EnsureSwarm") }
func (f *fakeOrch) EnsureNetwork(context.Context, string) error { return f.err("EnsureNetwork") }

func (f *fakeOrch) SecretExists(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.secrets[name]
	return ok, f.fail["SecretExists"]
}

func (f *fakeOrch) EnsureSecret(_ context.Context, name string, value []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["EnsureSecret:"+name]; err != nil {
		return false, err
	}
	if _, ok := f.secrets[name]; ok {
		return false, nil
	}
	f.secrets[name] = value
	return true, nil
}

func (f *fakeOrch) RemoveSecret(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.secrets, name)
	return f.fail["RemoveSecret"]
}

func (f *fakeOrch) UpsertCodebase(_ context.Context, s codebase.Spec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[s.Name] = s
	return f.fail["UpsertCodebase"]
}

func (f *fakeOrch) RemoveCodebase(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.specs, name)
	return nil
}

func (f *fakeOrch) Run(_ context.Context, cb string, cmd []string, out io.Writer) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, cb+": "+strings.Join(cmd, " "))
	io.WriteString(out, "ran "+cmd[0]+"\n")
	return f.exit, f.fail["Run"]
}

func (f *fakeOrch) UpdateImage(context.Context, string, string) error     { return f.err("UpdateImage") }
func (f *fakeOrch) UpdateCronImage(context.Context, string, string) error { return nil }

var dumpTarget = regexp.MustCompile(`> /backups/(\S+)/db\.sql`)

func (f *fakeOrch) DBJob(_ context.Context, cmd []string, _ io.Writer) (int, error) {
	if err := f.err("DBJob"); err != nil {
		return 0, err
	}
	if m := dumpTarget.FindStringSubmatch(cmd[len(cmd)-1]); m != nil {
		p := filepath.Join(f.dataDir, "backups", m[1], "db.sql")
		if err := os.WriteFile(p, []byte("-- dump\n-- Dump completed on 2026-12-24\n"), 0o600); err != nil {
			return 1, err
		}
	}
	return 0, nil
}

func (f *fakeOrch) CreateAppSecret(_ context.Context, s secret.Secret, _ []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	s.ID, s.CreatedAt = "s"+strconv.Itoa(f.n), time.Date(2026, 12, 24, 0, 0, f.n, 0, time.UTC)
	f.apps = append(f.apps, s)
	return nil
}

func (f *fakeOrch) ListAppSecrets(_ context.Context, cb string) ([]secret.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail["ListAppSecrets"]; err != nil {
		return nil, err
	}
	var out []secret.Secret
	for _, s := range f.apps {
		if cb == "" || s.Codebase == cb {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeOrch) RemoveAppSecret(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apps = slices.DeleteFunc(f.apps, func(s secret.Secret) bool { return s.ID == id })
	return nil
}

func (f *fakeOrch) SyncAppSecrets(context.Context, string, ...string) error { return nil }

// testColony is a colony on the test MariaDB (make testdb-up) with a fake
// orchestrator; it returns the orchestrator and the backup identity file.
func testColony(t *testing.T) (*fakeOrch, string) {
	t.Helper()
	if os.Getenv("COLONY_TEST_MARIADB_PORT") == "" {
		t.Skip("COLONY_TEST_MARIADB_PORT not set: make testdb-up")
	}
	port, _ := strconv.Atoi(os.Getenv("COLONY_TEST_MARIADB_PORT"))
	dir := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idFile := filepath.Join(dir, "id.txt")
	if err := os.WriteFile(idFile, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := cfgPath
	cfgPath = filepath.Join(dir, "config.yaml")
	t.Cleanup(func() { cfgPath = old })
	if err := os.WriteFile(rootPWPath(), []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "data")
	for _, d := range []string{"backups", "traefik/dynamic"} {
		if err := os.MkdirAll(filepath.Join(data, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := kernel.Config{
		BaseDomain: "example.test", ACMEEmail: "ops@example.test", DataDir: data, DB: kernel.DBMariaDB,
		BackupRecipients: []string{id.Recipient().String()},
		DBExternal:       kernel.DBExternal{Host: os.Getenv("COLONY_TEST_DB_HOST"), Port: port, User: "root"},
	}
	if err := kernel.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	f := newFakeOrch(data)
	swap(t, &newOrch, func(kernel.Config) (hostOrchestrator, error) { return f, nil })
	return f, idFile
}

var uniqN int

// uniq is a site or codebase name unique to this run.
func uniq(prefix string) string {
	uniqN++
	return prefix + strconv.FormatInt(time.Now().UnixNano()%1e9, 36) + strconv.Itoa(uniqN)
}

// ok runs args and fails the test unless they exit 0; it returns stdout.
func ok(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, code := run(t, "", args...)
	if code != 0 {
		t.Fatalf("%v: code %d stderr %q", args, code, stderr)
	}
	return out
}

// fails runs args and fails the test unless they exit non-zero with want in stderr.
func fails(t *testing.T, want string, args ...string) {
	t.Helper()
	_, stderr, code := run(t, "v", args...) // a value for secret set
	if code == 0 || !strings.Contains(stderr, want) {
		t.Errorf("%v: code %d stderr %q, want %q", args, code, stderr, want)
	}
}

func TestCommands(t *testing.T) {
	f, idFile := testColony(t)
	cb, stage, s := uniq("cb"), uniq("st"), uniq("s")

	if out := ok(t, "codebase", "add", cb, "--image", "img:1"); out != "codebase "+cb+" running img:1\n" {
		t.Errorf("codebase add: %q", out)
	}
	ok(t, "codebase", "add", stage, "--image", "img:2")
	if out := ok(t, "codebase", "list"); !strings.Contains(out, cb) || !strings.Contains(out, "img:1") {
		t.Errorf("codebase list: %q", out)
	}
	out := ok(t, "site", "create", s, "--codebase", cb)
	if !strings.Contains(out, "site "+s+" is ready: https://"+s+".example.test") {
		t.Errorf("site create: %q", out)
	}
	if out := ok(t, "site", "list"); !strings.Contains(out, s+".example.test") {
		t.Errorf("site list: %q", out)
	}
	ok(t, "domain", "add", s, "www."+s+".test")
	if out := ok(t, "site", "info", s); !strings.Contains(out, "www."+s+".test\n") || !strings.Contains(out, s+".example.test (primary)") {
		t.Errorf("site info: %q", out)
	}
	if out := ok(t, "domain", "list", s); !strings.Contains(out, "www."+s+".test") {
		t.Errorf("domain list: %q", out)
	}
	ok(t, "domain", "list")
	if out := ok(t, "drush", s, "--", "status"); out != "ran drush\n" {
		t.Errorf("drush: %q", out)
	}
	f.exit = 3
	if _, _, code := run(t, "", "drush", s, "--", "status"); code != 3 {
		t.Errorf("drush exit code %d", code)
	}
	f.exit = 0

	_, stderr, code := run(t, "", "deploy", cb, "--image", "img:3")
	if code != 0 || stderr != "deployed: 1, failed: 0\n" {
		t.Errorf("deploy: code %d stderr %q", code, stderr)
	}

	if out := ok(t, "site", "copy", s, s+"-st", "--codebase", stage); out != "site "+s+" copied to "+s+"-st\n" {
		t.Errorf("site copy: %q", out)
	}
	ok(t, "domain", "move", "www."+s+".test", s+"-st")
	ok(t, "domain", "remove", "www."+s+".test")

	archive := strings.TrimSpace(ok(t, "backup", s))
	if !strings.HasSuffix(archive, ".tar.gz.age") {
		t.Errorf("backup: %q", archive)
	}
	if out := ok(t, "backup", "--all"); !strings.Contains(out, s+": ") || !strings.Contains(out, s+"-st: ") {
		t.Errorf("backup --all: %q", out)
	}
	if out := ok(t, "restore", s, archive, "--identity", idFile, "--as", s+"-r"); out != "site "+s+"-r restored from "+archive+"\n" {
		t.Errorf("restore --as: %q", out)
	}
	if out := ok(t, "restore", s, archive, "--identity", idFile); out != "site "+s+" restored from "+archive+"\n" {
		t.Errorf("restore: %q", out)
	}

	out, stderr, code = run(t, "k3y\n", "secret", "set", "API_KEY", "--codebase", cb)
	if code != 0 || out != "secret API_KEY set\n" {
		t.Errorf("secret set: code %d %q %q", code, out, stderr)
	}
	if _, stderr, code := run(t, "v", "secret", "set", "SITE_KEY", "--site", s); code != 0 {
		t.Errorf("secret set --site: %q", stderr)
	}
	if out := ok(t, "secret", "list", "--codebase", cb); !strings.Contains(out, "(all)") || !strings.Contains(out, "SITE_KEY") {
		t.Errorf("secret list: %q", out)
	}
	ok(t, "secret", "rm", "API_KEY", "--codebase", cb)

	for _, x := range []string{s + "-r", s + "-st"} {
		ok(t, "site", "delete", x, "--yes", "--no-backup")
	}
	if out := ok(t, "site", "delete", s, "--yes"); !strings.Contains(out, "backup: ") || !strings.HasSuffix(out, "site "+s+" deleted\n") {
		t.Errorf("site delete: %q", out)
	}
	ok(t, "codebase", "remove", stage)
	if out := ok(t, "codebase", "remove", cb); out != "codebase "+cb+" removed\n" {
		t.Errorf("codebase remove: %q", out)
	}
}

// Every command reports what its module refuses.
func TestCommandErrors(t *testing.T) {
	f, idFile := testColony(t)
	cb, s := uniq("cb"), uniq("s")
	ok(t, "codebase", "add", cb, "--image", "img:1")
	ok(t, "site", "create", s, "--codebase", cb)
	ghost := uniq("gh")
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"invalid name", []string{"codebase", "add", "X", "--image", "i"}},
		{"not found", []string{"codebase", "remove", ghost}},
		{"does not exist", []string{"site", "create", uniq("s"), "--codebase", ghost}},
		{"not found", []string{"site", "info", ghost}},
		{"not found", []string{"site", "delete", ghost, "--yes"}},
		{"onto itself", []string{"site", "copy", s, s}},
		{"invalid host", []string{"domain", "add", s, "bad host"}},
		{"not found", []string{"domain", "remove", "nope.example"}},
		{"not found", []string{"domain", "move", "nope.example", s}},
		{"not found", []string{"deploy", ghost, "--image", "i"}},
		{"not found", []string{"drush", ghost, "--", "status"}},
		{"not found", []string{"backup", ghost}},
		{"no such file", []string{"restore", s, "missing.age", "--identity", idFile}},
		{"does not exist", []string{"secret", "set", "K", "--codebase", ghost}},
		{"no secret", []string{"secret", "rm", "K", "--codebase", cb}},
	} {
		fails(t, tc.want, tc.args...)
	}

	f.exit = 1
	_, stderr, code := run(t, "", "deploy", cb, "--image", "img:2")
	if code != 1 || !strings.Contains(stderr, "deployed: 0, failed: 1") {
		t.Errorf("failed deploy: code %d stderr %q", code, stderr)
	}
	f.exit = 0
	ok(t, "site", "delete", s, "--yes", "--no-backup")
	ok(t, "codebase", "remove", cb)
}

// With the registry gone after open, read commands report the error.
func TestCommandsRegistryDown(t *testing.T) {
	f, _ := testColony(t)
	f.fail["ListAppSecrets"] = errBoom
	swap(t, &openApp, func() (app, func(), error) {
		a, done, err := loadApp()
		if err == nil {
			done() // closes the registry
		}
		return a, func() {}, err
	})
	for _, args := range [][]string{
		{"codebase", "list"}, {"site", "list"}, {"domain", "list"}, {"backup", "--all"}, {"secret", "list"},
	} {
		fails(t, "", args...)
	}
}

// Of the sites, backup --all skips what is not active and reports what fails.
func TestBackupAll(t *testing.T) {
	f, _ := testColony(t)
	cb, good, broken := uniq("cb"), uniq("s"), uniq("s")
	ok(t, "codebase", "add", cb, "--image", "i")
	ok(t, "site", "create", good, "--codebase", cb)
	f.exit = 1
	fails(t, "exited with status 1", "site", "create", broken, "--codebase", cb)
	f.exit = 0
	if out := ok(t, "codebase", "list"); !strings.Contains(out, cb) {
		t.Errorf("codebase list: %q", out)
	}
	out := ok(t, "backup", "--all")
	if !strings.Contains(out, good+": ") || strings.Contains(out, broken) {
		t.Errorf("backup --all: %q", out)
	}
	f.mu.Lock()
	f.fail["DBJob"] = errs.ErrNotFound // deleted meanwhile: skipped
	f.mu.Unlock()
	if out := ok(t, "backup", "--all"); strings.Contains(out, good) {
		t.Errorf("a vanished site backed up: %q", out)
	}
	f.mu.Lock()
	f.fail["DBJob"] = errBoom
	f.mu.Unlock()
	_, stderr, code := run(t, "", "backup", "--all")
	if code != 1 || !strings.Contains(stderr, good+": ") || !strings.Contains(stderr, "backups failed") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
	for _, s := range []string{good, broken} {
		ok(t, "site", "delete", s, "--yes", "--no-backup")
	}
	ok(t, "codebase", "remove", cb)
}

func TestSecretSetStdinErrors(t *testing.T) {
	testColony(t)
	root := newRootCmd(false)
	root.SetArgs([]string{"secret", "set", "K", "--codebase", "c"})
	root.SetIn(iotest.ErrReader(errBoom))
	root.SetOut(io.Discard)
	var errb strings.Builder
	if code := execute(t.Context(), root, &errb); code != 1 || !strings.Contains(errb.String(), "boom") {
		t.Errorf("code %d stderr %q", code, errb.String())
	}
	null, err := os.Open(os.DevNull) // a terminal-like (character device) stdin gets a prompt
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	root = newRootCmd(false)
	root.SetArgs([]string{"secret", "set", "K", "--codebase", "c"})
	root.SetIn(null)
	errb.Reset()
	root.SetErr(&errb)
	execute(t.Context(), root, &errb)
	if !strings.Contains(errb.String(), "end with Ctrl-D") {
		t.Errorf("stderr %q", errb.String())
	}
}

func TestOpenAppErrors(t *testing.T) {
	testColony(t)
	swap(t, &newOrch, func(kernel.Config) (hostOrchestrator, error) { return nil, errBoom })
	fails(t, "boom", "site", "list")
	cfg, _ := kernel.LoadConfig(cfgPath)
	newOrch = func(kernel.Config) (hostOrchestrator, error) { return newFakeOrch(""), nil }
	both := cfg
	both.BackupS3, both.BackupAzure = kernel.BackupS3{Bucket: "b"}, kernel.BackupAzure{Account: "a"}
	saveCfg(t, both)
	fails(t, "not both", "site", "list")
	bad := cfg
	bad.DBExternal.CAFile = "/nonexistent/ca.pem"
	saveCfg(t, bad)
	fails(t, "no such file", "site", "list")
}

func TestNewOrchestrator(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	if _, err := newOrchestrator(kernel.Config{DB: kernel.DBMariaDB, DataDir: "/d", TrustedProxies: []string{"10.0.0.0/8"}}); err != nil {
		t.Errorf("newOrchestrator: %v", err)
	}
	t.Setenv("DOCKER_HOST", "not a host")
	if _, err := newOrchestrator(kernel.Config{DB: kernel.DBMariaDB, DataDir: "/d"}); err == nil {
		t.Error("bad DOCKER_HOST: want error")
	}
}

// failingRepo fails ListSites and ListDomains, as the method named in fail.
type failingRepo struct {
	site.Repo
	fail string
}

func (r failingRepo) ListSites(ctx context.Context, cb string) ([]site.Site, error) {
	if r.fail == "ListSites" {
		return nil, errBoom
	}
	return r.Repo.ListSites(ctx, cb)
}

func (r failingRepo) ListDomains(ctx context.Context, s string) ([]site.Domain, error) {
	if r.fail == "ListDomains" {
		return nil, errBoom
	}
	return r.Repo.ListDomains(ctx, s)
}

// The second query of a listing fails.
func TestListingsSecondQuery(t *testing.T) {
	testColony(t)
	for _, tc := range []struct {
		fail string
		args []string
	}{
		{"ListSites", []string{"codebase", "list"}},
		{"ListDomains", []string{"site", "list"}},
	} {
		swap(t, &openApp, func() (app, func(), error) {
			a, done, err := loadApp()
			if err == nil {
				sites := *a.sites
				sites.Repo = failingRepo{sites.Repo, tc.fail}
				a.sites = &sites
			}
			return a, done, err
		})
		fails(t, "boom", tc.args...)
	}
}

func TestOpenStoreTokenDSN(t *testing.T) {
	t.Setenv("AWS_REGION", "eu-central-1")
	_, err := openStore(kernel.Config{DB: kernel.DBMariaDB, DBExternal: kernel.DBExternal{Host: "h", User: "u", CAFile: "/nonexistent/ca.pem", Auth: kernel.DBAuthAWSIAM}})
	if err == nil {
		t.Error("missing CA: want error")
	}
}

func TestAgentCmdNeedsRoot(t *testing.T) {
	swap(t, &geteuid, func() int { return 1000 })
	if _, stderr, code := runInitCmd(t, "agent"); code != 1 || !strings.Contains(stderr, "must run as root") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}
