package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/bilaldmr/colony/internal/adapters/sqldb"
	"github.com/bilaldmr/colony/internal/kernel"
)

// swap sets *p to v for the rest of the test.
func swap[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// commands makes every external command succeed, except those whose name
// and arguments contain fail, which exit 1 saying "nope".
func commands(fail string) func(ctx context.Context, name string, args ...string) *exec.Cmd {
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if fail != "" && strings.Contains(name+" "+strings.Join(args, " "), fail) {
			return exec.CommandContext(ctx, "sh", "-c", "echo nope; exit 1")
		}
		return exec.CommandContext(ctx, "true")
	}
}

// onHost runs as root on a host with a colony group, systemd, and commands
// that succeed; files that init would chown to root stay ours.
func onHost(t *testing.T) {
	t.Helper()
	swap(t, &geteuid, func() int { return 0 })
	swap(t, &chown, func(string, int, int) error { return nil })
	swap(t, &lookupGroup, func(string) (*user.Group, error) { return &user.Group{Gid: "0"}, nil })
	swap(t, &command, commands(""))
	swap(t, &lookPath, func(string) (string, error) { return "/bin/systemctl", nil })
	swap(t, &agentUnit, filepath.Join(t.TempDir(), "colony-agent.service"))
	swap(t, &migrateRetry, time.Millisecond)
}

// initHost prepares a first init on the test MariaDB as a managed database:
// cfgPath in a fresh /etc/colony with db_root, and init's flags.
func initHost(t *testing.T) (*fakeOrch, []string) {
	t.Helper()
	if os.Getenv("COLONY_TEST_MARIADB_PORT") == "" {
		t.Skip("COLONY_TEST_MARIADB_PORT not set: make testdb-up")
	}
	onHost(t)
	dir := t.TempDir()
	swap(t, &cfgPath, filepath.Join(dir, "etc", "config.yaml"))
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootPWPath(), []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, _ := age.GenerateHybridIdentity()
	data := filepath.Join(dir, "data")
	f := newFakeOrch(data)
	swap(t, &newOrch, func(kernel.Config) (hostOrchestrator, error) { return f, nil })
	return f, []string{
		"init", "--base-domain", "Example.TEST", "--acme-email", "ops@example.test", "--data-dir", data,
		"--backup-recipient", id.Recipient().String(), "--db-host", os.Getenv("COLONY_TEST_DB_HOST"),
		"--db-port", os.Getenv("COLONY_TEST_MARIADB_PORT"), "--db-user", "root",
	}
}

func TestInit(t *testing.T) {
	f, args := initHost(t)
	out, stderr, code := runInitCmd(t, append(args, "--trusted-proxy", "130.176.0.0/18")...)
	if code != 0 || !strings.Contains(out, "colony is ready") || !strings.Contains(out, "Back up "+rootPWPath()) {
		t.Fatalf("init: code %d out %q stderr %q", code, out, stderr)
	}
	if _, ok := f.secrets[registryRO]; !ok {
		t.Error("no registry secret")
	}
	data := args[6]
	for _, p := range []string{"stack.yml", "traefik/dynamic/colony.yml", "files", "private", "tmp", "backups"} {
		if _, err := os.Stat(filepath.Join(data, p)); err != nil {
			t.Error(err)
		}
	}
	if b, err := os.ReadFile(agentUnit); err != nil || !strings.Contains(string(b), " agent --config "+cfgPath) {
		t.Errorf("agent unit: %v %q", err, b)
	}
	// A re-run keeps the engine, keys, proxies and database.
	if _, stderr, code := runInitCmd(t, "init", "--base-domain", "example.test", "--acme-email", "ops@example.test", "--data-dir", data); code != 0 {
		t.Fatalf("re-run: %q", stderr)
	}
	cfg, err := kernel.LoadConfig(cfgPath)
	if err != nil || cfg.DB != kernel.DBMariaDB || len(cfg.BackupRecipients) != 1 || cfg.TrustedProxies[0] != "130.176.0.0/18" || cfg.DBExternal.User != "root" {
		t.Errorf("kept config = %+v, %v", cfg, err)
	}
}

func runInitCmd(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	root := newRootCmd(true)
	var out, errb bytes.Buffer
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&errb)
	code := execute(t.Context(), root, &errb)
	return out.String(), errb.String(), code
}

// RDS IAM: no password, the old one is dropped, and the registry opens with tokens.
func TestInitTokens(t *testing.T) {
	f, args := initHost(t)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("ca"), 0o644)
	f.secrets[dbRootName] = []byte("old")
	swap(t, &openStoreFn, func(kernel.Config) (*sqldb.Store, error) { return testStore(t), nil })
	args = append(args[:len(args)-6], "--db", "postgres", "--db-host", "pg.example", "--db-user", "colony_admin", "--db-ca-file", ca, "--db-auth", "aws-iam")
	out, stderr, code := runInitCmd(t, args...)
	if code != 0 || !strings.Contains(out, "No database password: the admin signs in with aws-iam tokens.") {
		t.Fatalf("code %d out %q stderr %q", code, out, stderr)
	}
	if _, ok := f.secrets[dbRootName]; ok {
		t.Error("the old root password secret is kept")
	}
}

// testStore opens and migrates the registry on the test MariaDB.
func testStore(t *testing.T) *sqldb.Store {
	t.Helper()
	s, err := sqldb.Open(kernel.DBMariaDB, os.Getenv("COLONY_TEST_MARIADB_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestInitErrors(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(t *testing.T, f *fakeOrch, args []string) []string
	}{
		{"not root", "must run as root", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &geteuid, func() int { return 1000 })
			return a
		}},
		{"base domain", "invalid host", func(_ *testing.T, _ *fakeOrch, a []string) []string { a[2] = "bad host"; return a }},
		{"unreadable config", "is a directory", func(_ *testing.T, _ *fakeOrch, a []string) []string { os.Mkdir(cfgPath, 0o755); return a }},
		{"engine change", "cannot change after init", func(t *testing.T, _ *fakeOrch, a []string) []string {
			saveCfg(t, kernel.Config{DB: kernel.DBMariaDB, DBExternal: kernel.DBExternal{Host: "h", User: "u"}})
			return append(a, "--db", "postgres")
		}},
		{"database move", "cannot move between the stack and --db-host", func(t *testing.T, _ *fakeOrch, a []string) []string {
			saveCfg(t, kernel.Config{DB: kernel.DBMariaDB})
			return a
		}},
		{"recipient", "age", func(_ *testing.T, _ *fakeOrch, a []string) []string { a[8] = "nope"; return a }},
		{"db flags", "--db-port", func(_ *testing.T, _ *fakeOrch, a []string) []string { a[12] = "70000"; return a }},
		{"proxy", "trusted proxy", func(_ *testing.T, _ *fakeOrch, a []string) []string { return append(a, "--trusted-proxy", "cdn") }},
		{"email", "invalid ACME email", func(_ *testing.T, _ *fakeOrch, a []string) []string { a[4] = "ops"; return a }},
		{"orchestrator", "boom", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &newOrch, func(kernel.Config) (hostOrchestrator, error) { return nil, errBoom })
			return a
		}},
		{"swarm", "boom", func(_ *testing.T, f *fakeOrch, a []string) []string { f.fail["EnsureSwarm"] = errBoom; return a }},
		{"dirs", "groupadd colony", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &command, commands("groupadd"))
			return a
		}},
		{"no password", "write the password of root@", func(_ *testing.T, _ *fakeOrch, a []string) []string { os.Remove(rootPWPath()); return a }},
		{"old token secret", "boom", func(_ *testing.T, f *fakeOrch, a []string) []string {
			f.fail["RemoveSecret"] = errBoom
			return tokenArgs(a)
		}},
		{"registry secret", "boom", func(_ *testing.T, f *fakeOrch, a []string) []string {
			f.fail["EnsureSecret:"+registryRO] = errBoom
			return a
		}},
		{"config chown", "boom", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &chown, func(p string, _, _ int) error {
				if p == cfgPath {
					return errBoom
				}
				return nil
			})
			return a
		}},
		{"stack", "docker stack deploy", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &command, commands("stack deploy"))
			return a
		}},
		{"registry", "boom", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &openStoreFn, func(kernel.Config) (*sqldb.Store, error) { return nil, errBoom })
			return a
		}},
		{"migration", "not reachable at", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &migrateTimeout, 0)
			swap(t, &openStoreFn, func(kernel.Config) (*sqldb.Store, error) { s := testStore(t); s.Close(); return s, nil })
			return a
		}},
		{"wire", "set backup_s3 or backup_azure, not both", func(t *testing.T, _ *fakeOrch, a []string) []string {
			saveCfg(t, kernel.Config{
				DB: kernel.DBMariaDB, DBExternal: kernel.DBExternal{Host: "h", User: "root"},
				BackupS3: kernel.BackupS3{Bucket: "b"}, BackupAzure: kernel.BackupAzure{Account: "a"},
			})
			return a
		}},
		{"routes", "colony.yml", func(t *testing.T, _ *fakeOrch, a []string) []string {
			os.MkdirAll(filepath.Join(a[6], "traefik", "dynamic", "colony.yml"), 0o755)
			return a
		}},
		{"agent", "boom", func(t *testing.T, _ *fakeOrch, a []string) []string {
			swap(t, &executable, func() (string, error) { return "", errBoom })
			return a
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, args := initHost(t)
			args = tc.setup(t, f, args)
			_, stderr, code := runInitCmd(t, args...)
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Errorf("code %d stderr %q, want %q", code, stderr, tc.want)
			}
		})
	}
}

// tokenArgs turns initHost's flags into a PostgreSQL with RDS IAM.
func tokenArgs(a []string) []string {
	ca := filepath.Join(filepath.Dir(cfgPath), "ca.pem")
	os.WriteFile(ca, []byte("ca"), 0o644)
	return append(a[:len(a)-6], "--db", "postgres", "--db-host", "pg.example", "--db-user", "colony_admin", "--db-ca-file", ca, "--db-auth", "aws-iam")
}

func saveCfg(t *testing.T, c kernel.Config) {
	t.Helper()
	if err := kernel.SaveConfig(cfgPath, c); err != nil {
		t.Fatal(err)
	}
}

// Secrets made by a failed init are removed again.
func TestInitRemovesItsSecretsOnFailure(t *testing.T) {
	f, args := initHost(t)
	swap(t, &command, commands("stack deploy"))
	if _, _, code := runInitCmd(t, args...); code != 1 {
		t.Fatal("init passed")
	}
	if len(f.secrets) != 0 {
		t.Errorf("left behind: %v", f.secrets)
	}
}

// Without write access to /etc, the config is not saved (as a non-root user).
func TestInitConfigNotWritable(t *testing.T) {
	f, args := initHost(t)
	f.secrets[dbRootName] = []byte("x")
	args = tokenArgs(args)
	if err := os.Chmod(filepath.Dir(cfgPath), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Dir(cfgPath), 0o755) })
	if _, stderr, code := runInitCmd(t, args...); code != 1 || !strings.Contains(stderr, "permission denied") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

func TestInitConfigDirNotCreatable(t *testing.T) {
	_, args := initHost(t)
	ro := filepath.Join(t.TempDir(), "ro")
	os.Mkdir(ro, 0o500)
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	swap(t, &cfgPath, filepath.Join(ro, "etc", "config.yaml"))
	if _, stderr, code := runInitCmd(t, args...); code != 1 || !strings.Contains(stderr, "permission denied") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

type fakeRegistry struct {
	fakeReg
	userErr, grantErr error
	users             []string
}

func (r *fakeRegistry) EnsureUser(_ context.Context, u, _ string) error {
	r.users = append(r.users, u)
	return r.userErr
}

func (r *fakeRegistry) GrantRegistryRead(context.Context, string) error { return r.grantErr }

func TestPrepareRegistry(t *testing.T) {
	cfg := kernel.Config{DB: kernel.DBMariaDB}
	ctx := t.Context()
	r := &fakeRegistry{}
	if err := prepareRegistry(ctx, r, cfg, false, ""); err != nil || len(r.users) != 0 {
		t.Errorf("kept password: %v %v", err, r.users)
	}
	if err := prepareRegistry(ctx, &fakeRegistry{userErr: errBoom}, cfg, true, "pw"); !errors.Is(err, errBoom) {
		t.Errorf("user: %v", err)
	}
	if err := prepareRegistry(ctx, &fakeRegistry{grantErr: errBoom}, cfg, false, ""); !errors.Is(err, errBoom) {
		t.Errorf("grant: %v", err)
	}
}

func TestMigrateWhenUpTimesOut(t *testing.T) {
	swap(t, &migrateTimeout, 0)
	err := migrateWhenUp(t.Context(), &fakeReg{fails: 9}, kernel.Config{DB: kernel.DBMariaDB, DataDir: "/d"})
	if err == nil || !strings.Contains(err.Error(), "mariadb not reachable over its socket in /d/dbsock") {
		t.Errorf("stack: %v", err)
	}
}

func TestEnsureRootPW(t *testing.T) {
	ctx := t.Context()
	swap(t, &cfgPath, filepath.Join(t.TempDir(), "config.yaml"))
	swap(t, &chown, func(string, int, int) error { return nil })
	stack := kernel.Config{DB: kernel.DBMariaDB}

	f := newFakeOrch("")
	if made, err := ensureRootPW(ctx, f, stack); err != nil || !made || len(f.secrets[dbRootName]) != 64 {
		t.Fatalf("generated: %v %v %q", made, err, f.secrets[dbRootName])
	}
	if pw, _ := readRootPW(); pw != string(f.secrets[dbRootName]) {
		t.Errorf("db_root %q", pw)
	}
	os.Remove(rootPWPath())
	if _, err := ensureRootPW(ctx, f, stack); err == nil || !strings.Contains(err.Error(), "exists but") {
		t.Errorf("secret without db_root: %v", err)
	}
	f = newFakeOrch("")
	f.fail["EnsureSecret:"+dbRootName] = errBoom
	if _, err := ensureRootPW(ctx, f, stack); !errors.Is(err, errBoom) {
		t.Errorf("secret: %v", err)
	}
	os.Remove(rootPWPath())
	os.Mkdir(rootPWPath(), 0o700)
	if _, err := ensureRootPW(ctx, newFakeOrch(""), stack); err == nil {
		t.Error("unreadable db_root: want error")
	}
}

func TestReadRootPWPermission(t *testing.T) {
	swap(t, &cfgPath, filepath.Join(t.TempDir(), "config.yaml"))
	os.WriteFile(rootPWPath(), []byte("pw"), 0o000)
	if _, err := readRootPW(); err == nil || !strings.Contains(err.Error(), "must run as root") {
		t.Errorf("err = %v (run the tests as a non-root user)", err)
	}
}

func TestMakeDirs(t *testing.T) {
	onHost(t)
	ctx := t.Context()
	data := filepath.Join(t.TempDir(), "data")
	var owners []string
	swap(t, &chown, func(p string, uid, _ int) error {
		owners = append(owners, filepath.Base(p)+":"+strconv.Itoa(uid))
		return nil
	})
	if gid, err := makeDirs(ctx, kernel.Config{DB: kernel.DBPostgres, DataDir: data}); err != nil || gid != 0 {
		t.Fatalf("makeDirs = %d, %v", gid, err)
	}
	if owners[1] != "dbsock:"+strconv.Itoa(postgresUID) {
		t.Errorf("owners = %v", owners)
	}
	file := filepath.Join(t.TempDir(), "f")
	os.WriteFile(file, nil, 0o644)
	for name, setup := range map[string]func(t *testing.T) kernel.Config{
		"group lookup": func(t *testing.T) kernel.Config {
			swap(t, &lookupGroup, func(string) (*user.Group, error) { return nil, errBoom })
			return kernel.Config{DataDir: data}
		},
		"gid": func(t *testing.T) kernel.Config {
			swap(t, &lookupGroup, func(string) (*user.Group, error) { return &user.Group{Gid: "x"}, nil })
			return kernel.Config{DataDir: data}
		},
		"mkdir": func(*testing.T) kernel.Config { return kernel.Config{DataDir: filepath.Join(file, "d")} },
		"chown": func(t *testing.T) kernel.Config {
			swap(t, &chown, func(string, int, int) error { return errBoom })
			return kernel.Config{DataDir: data}
		},
		"chmod": func(t *testing.T) kernel.Config {
			swap(t, &chmod, func(string, os.FileMode) error { return errBoom })
			return kernel.Config{DataDir: data}
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := makeDirs(ctx, setup(t)); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestPrepareSwarm(t *testing.T) {
	ctx := t.Context()
	f := newFakeOrch("")
	if err := prepareSwarm(ctx, f, "cloudflare"); err == nil || !strings.Contains(err.Error(), dnsToken+" is missing") {
		t.Errorf("no token: %v", err)
	}
	f.secrets[dnsToken] = []byte("t")
	if err := prepareSwarm(ctx, f, "cloudflare"); err != nil {
		t.Errorf("token: %v", err)
	}
	for _, m := range []string{"SecretExists", "EnsureNetwork", "EnsureSwarm"} {
		f := newFakeOrch("")
		f.secrets[dnsToken] = []byte("t")
		f.fail[m] = errBoom
		if err := prepareSwarm(ctx, f, "cloudflare"); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v", m, err)
		}
	}
}

func TestInstallAgent(t *testing.T) {
	onHost(t)
	ctx := t.Context()
	var out bytes.Buffer
	if err := installAgent(ctx, &out); err != nil {
		t.Fatal(err)
	}
	swap(t, &command, commands("restart"))
	if err := installAgent(ctx, &out); err == nil || !strings.Contains(err.Error(), "systemctl restart colony-agent") {
		t.Errorf("systemctl: %v", err)
	}
	swap(t, &agentUnit, filepath.Join(t.TempDir(), "missing", "unit"))
	if err := installAgent(ctx, &out); err == nil {
		t.Error("unit not writable: want error")
	}
	swap(t, &evalSymlinks, func(string) (string, error) { return "", errBoom })
	if err := installAgent(ctx, &out); !errors.Is(err, errBoom) {
		t.Errorf("symlinks: %v", err)
	}
}

// asRole makes every peer a user with role (a name from roleNames).
func asRole(t *testing.T, role string) {
	t.Helper()
	swap(t, &lookupID, func(id string) (*user.User, error) { return &user.User{Uid: id, Username: "tester"}, nil })
	swap(t, &groupIDs, func(*user.User) ([]string, error) { return []string{"g"}, nil })
	swap(t, &lookupGroupID, func(string) (*user.Group, error) { return &user.Group{Name: "colony-" + role}, nil })
}

func TestUserRoleLookups(t *testing.T) {
	asRole(t, "ops")
	if name, role := userRole(1000); name != "tester" || role != roleOps {
		t.Errorf("ops: %s %d", name, role)
	}
	if _, role := userRole(0); role != roleAdmin {
		t.Errorf("root: %d", role)
	}
	swap(t, &lookupGroupID, func(string) (*user.Group, error) { return nil, errBoom })
	if _, role := userRole(1000); role != roleNone {
		t.Errorf("unknown group: %d", role)
	}
	swap(t, &groupIDs, func(*user.User) ([]string, error) { return nil, errBoom })
	if _, role := userRole(1000); role != roleNone {
		t.Errorf("no groups: %d", role)
	}
	swap(t, &lookupID, func(string) (*user.User, error) { return nil, errBoom })
	if name, role := userRole(1000); name != "uid 1000" || role != roleNone {
		t.Errorf("unknown user: %s %d", name, role)
	}
}

func TestPeerUIDErrors(t *testing.T) {
	if _, err := peerUID(&net.UnixConn{}); err == nil {
		t.Error("no socket: want error")
	}
	if _, err := sockUID(-1); err == nil {
		t.Error("bad fd: want error")
	}
}

// runAgent serves requests on its socket until cancelled.
func TestRunAgent(t *testing.T) {
	onHost(t)
	redirectAudit(t)
	asRole(t, "viewer")
	sock := filepath.Join(sockDir(t), "run", "agent.sock")
	t.Setenv("COLONY_AGENT_SOCKET", sock)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- runAgent(ctx) }()
	var c net.Conn
	var err error
	for range 200 {
		if c, err = new(net.Dialer).DialContext(t.Context(), "unix", sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	sendRequest(t, c, "version")
	if stdout, _, exit := collect(t, c); exit != 0 || stdout != version+"\n" {
		t.Errorf("exit %d stdout %q", exit, stdout)
	}
	c.Close()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("runAgent = %v", err)
	}
}

func TestRunAgentErrors(t *testing.T) {
	file := filepath.Join(sockDir(t), "f")
	os.WriteFile(file, nil, 0o644)
	for name, setup := range map[string]func(t *testing.T) string{
		"mkdir":  func(*testing.T) string { return filepath.Join(file, "d", "s.sock") },
		"listen": func(t *testing.T) string { return filepath.Join(sockDir(t), strings.Repeat("x", 120)) },
		"group": func(t *testing.T) string {
			swap(t, &lookupGroup, func(string) (*user.Group, error) { return nil, errBoom })
			return filepath.Join(sockDir(t), "s.sock")
		},
		"gid": func(t *testing.T) string {
			swap(t, &lookupGroup, func(string) (*user.Group, error) { return &user.Group{Gid: "x"}, nil })
			return filepath.Join(sockDir(t), "s.sock")
		},
		"chown": func(t *testing.T) string {
			swap(t, &chown, func(string, int, int) error { return errBoom })
			return filepath.Join(sockDir(t), "s.sock")
		},
		"chmod": func(t *testing.T) string {
			swap(t, &chmod, func(string, os.FileMode) error { return errBoom })
			return filepath.Join(sockDir(t), "s.sock")
		},
		"accept": func(t *testing.T) string {
			swap(t, &chmod, func(string, os.FileMode) error { return nil }) // Close removed the socket file
			swap(t, &listenUnix, func(n string, a *net.UnixAddr) (*net.UnixListener, error) {
				ln, err := net.ListenUnix(n, a)
				if err == nil {
					ln.Close() // the next Accept fails, not cancelled
				}
				return ln, err
			})
			return filepath.Join(sockDir(t), "s.sock")
		},
	} {
		t.Run(name, func(t *testing.T) {
			onHost(t)
			t.Setenv("COLONY_AGENT_SOCKET", setup(t))
			if err := runAgent(t.Context()); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestMainEntry(t *testing.T) {
	redirectAudit(t)
	missingConfig(t)
	t.Setenv("COLONY_AGENT_SOCKET", filepath.Join(sockDir(t), "none.sock"))
	var code int
	swap(t, &exit, func(c int) { code = c })
	for _, tc := range []struct {
		name  string
		euid  int
		args  []string
		code  int
		audit bool
	}{
		{"init needs root", 1000, []string{"init"}, 1, false},
		{"help without the agent", 1000, []string{"version"}, 0, false},
		{"through the agent", 1000, []string{"site", "list"}, 1, false},
		{"root", 0, []string{"version"}, 0, true},
		{"root agent", 0, []string{"agent", "--bogus"}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			os.Remove(auditPath)
			swap(t, &geteuid, func() int { return tc.euid })
			swap(t, &os.Args, append([]string{"colony"}, tc.args...))
			t.Setenv("SUDO_USER", "")
			capture(t, "", main)
			if code != tc.code {
				t.Errorf("code %d, want %d", code, tc.code)
			}
			if _, err := os.Stat(auditPath); (err == nil) != tc.audit {
				t.Errorf("audited: %v, want %v", err == nil, tc.audit)
			}
		})
	}
	t.Setenv("COLONY_CONFIG", "/x/config.yaml")
	t.Setenv("SUDO_USER", "alice")
	swap(t, &geteuid, func() int { return 0 })
	swap(t, &os.Args, []string{"colony", "version"})
	capture(t, "", main)
	if cfgPath != "/x/config.yaml" || lastAudit(t).User != "alice" {
		t.Errorf("cfgPath %q", cfgPath)
	}
}

// A peer whose credentials cannot be read gets nothing.
func TestServeWithoutPeerCredentials(t *testing.T) {
	swap(t, &sockUIDFn, func(int) (int, error) { return 0, errBoom })
	_, done := agentConn(t)
	waitDone(t, done) // returns before reading a request
	if _, err := os.Stat(auditPath); err == nil {
		t.Error("audited")
	}
}

// Stdin sent to a command that never reads it does not block the agent.
func TestServeUnreadStdin(t *testing.T) {
	asRole(t, "viewer")
	c, done := agentConn(t)
	sendRequest(t, c, "version")
	_ = writeFrame(c, frameStdin, []byte("ignored"))
	if _, _, exit := collect(t, c); exit != 0 {
		t.Errorf("exit %d", exit)
	}
	c.Close()
	waitDone(t, done)
}
