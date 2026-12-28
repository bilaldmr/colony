package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/adapters/sqldb"
	"github.com/bilaldmr/colony/internal/kernel"
)

// clusterColony is testColony on Kubernetes: the config has a kubernetes
// section and the orchestrator is newKube's.
func clusterColony(t *testing.T) (*fakeOrch, kernel.Config) {
	t.Helper()
	f, _ := testColony(t)
	cfg, err := kernel.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Kubernetes = kernel.Kubernetes{Namespace: "colony", Claim: "colony-data"}
	saveCfg(t, cfg)
	swap(t, &newOrch, func(kernel.Config) (hostOrchestrator, error) { return nil, errBoom }) // never Swarm
	swap(t, &newKube, func(kernel.Config) (orchestrator, error) { return f, nil })
	swap(t, &chown, func(string, int, int) error { return nil })
	return f, cfg
}

func TestClusterInit(t *testing.T) {
	f, cfg := clusterColony(t)
	out, stderr, code := runInitCmd(t, "cluster-init")
	if code != 0 || !strings.Contains(out, "Point a wildcard DNS record *.example.test at the Traefik service") {
		t.Fatalf("code %d out %q stderr %q", code, out, stderr)
	}
	if _, ok := f.secrets[registryRO]; !ok {
		t.Error("no registry secret")
	}
	for _, p := range []string{"files", "private", "tmp", "backups", "traefik/dynamic/colony.yml"} {
		if _, err := os.Stat(filepath.Join(cfg.DataDir, p)); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "dbsock")); err == nil {
		t.Error("dbsock without a stack database")
	}
	// The commands run on Kubernetes; a re-run keeps the secret.
	ok(t, "codebase", "list")
	if _, _, code := runInitCmd(t, "cluster-init"); code != 0 {
		t.Error("re-run failed")
	}
	// init is for hosts.
	swap(t, &geteuid, func() int { return 0 })
	if _, stderr, code := runInitCmd(t, "init", "--base-domain", "example.test", "--acme-email", "ops@example.test"); code != 1 ||
		!strings.Contains(stderr, "the Helm chart sets it up") {
		t.Errorf("init on Kubernetes: %d %q", code, stderr)
	}
}

func TestClusterInitErrors(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(t *testing.T, f *fakeOrch, cfg kernel.Config)
	}{
		{"no config", "no such file", func(*testing.T, *fakeOrch, kernel.Config) { os.Remove(cfgPath) }},
		{"on a host", "has no kubernetes section", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.Kubernetes = kernel.Kubernetes{}
			saveCfg(t, cfg)
		}},
		{"stack database", "colony uses a managed database", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.DBExternal = kernel.DBExternal{}
			saveCfg(t, cfg)
		}},
		{"recipients", "age", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.BackupRecipients = nil
			saveCfg(t, cfg)
		}},
		{"database", "--db-port", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.DBExternal.Port = 70000
			saveCfg(t, cfg)
		}},
		{"proxies", "trusted proxy", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.TrustedProxies = []string{"cdn"}
			saveCfg(t, cfg)
		}},
		{"volume", "boom", func(t *testing.T, _ *fakeOrch, _ kernel.Config) {
			swap(t, &chown, func(string, int, int) error { return errBoom })
		}},
		{"orchestrator", "boom", func(t *testing.T, _ *fakeOrch, _ kernel.Config) {
			swap(t, &newKube, func(kernel.Config) (orchestrator, error) { return nil, errBoom })
		}},
		{"secret", "boom", func(_ *testing.T, f *fakeOrch, _ kernel.Config) { f.fail["EnsureSecret:"+registryRO] = errBoom }},
		{"registry", "boom", func(t *testing.T, _ *fakeOrch, _ kernel.Config) {
			swap(t, &openStoreFn, func(kernel.Config) (*sqldb.Store, error) { return nil, errBoom })
		}},
		{"migration", "not reachable at", func(t *testing.T, _ *fakeOrch, _ kernel.Config) {
			swap(t, &migrateTimeout, 0)
			swap(t, &openStoreFn, func(kernel.Config) (*sqldb.Store, error) { s := testStore(t); s.Close(); return s, nil })
		}},
		{"wire", "not both", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			cfg.BackupS3, cfg.BackupAzure = kernel.BackupS3{Bucket: "b"}, kernel.BackupAzure{Account: "a"}
			saveCfg(t, cfg)
		}},
		{"routes", "colony.yml", func(t *testing.T, _ *fakeOrch, cfg kernel.Config) {
			os.MkdirAll(filepath.Join(cfg.DataDir, "traefik", "dynamic", "colony.yml"), 0o755)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, cfg := clusterColony(t)
			tc.setup(t, f, cfg)
			_, stderr, code := runInitCmd(t, "cluster-init")
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Errorf("code %d stderr %q, want %q", code, stderr, tc.want)
			}
			if tc.name == "routes" {
				if _, ok := f.secrets[registryRO]; ok {
					t.Error("the new registry secret is kept after a failure")
				}
			}
		})
	}
}

func TestNewKubernetes(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	k := kernel.Config{DB: kernel.DBMariaDB, Kubernetes: kernel.Kubernetes{Namespace: "colony", Claim: "data"}}
	if _, err := newKubernetes(k); err == nil {
		t.Error("no cluster: want error")
	}
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte("apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: \"https://127.0.0.1:1\"}}]\n"+
		"users: [{name: u, user: {token: t}}]\ncontexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\n"), 0o600)
	t.Setenv("KUBECONFIG", cfg)
	k.TrustedProxies = []string{"10.0.0.0/8"}
	if _, err := newKubernetes(k); err != nil {
		t.Errorf("newKubernetes: %v", err)
	}
	// RDS IAM tokens need an RDS endpoint (its region).
	k.DB = kernel.DBPostgres
	k.DBExternal = kernel.DBExternal{Host: "pg.example", User: "u", Auth: kernel.DBAuthAWSIAM, CAFile: "/ca"}
	if _, err := newKubernetes(k); err == nil {
		t.Error("not an RDS endpoint: want error")
	}
}
