package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
)

func TestWriteRootOnlyErrors(t *testing.T) {
	dir := t.TempDir()
	// the directory does not exist
	if err := writeRootOnly(filepath.Join(dir, "nope", "f"), "v"); err == nil {
		t.Error("missing directory: want error")
	}
	// a non-root user cannot chown to root: the write fails and leaves nothing behind.
	// As root it succeeds with mode 0400.
	p := filepath.Join(dir, "secret")
	err := writeRootOnly(p, "value")
	if os.Geteuid() == 0 {
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		fi, _ := os.Stat(p)
		if string(b) != "value\n" || fi.Mode().Perm() != 0o400 {
			t.Errorf("content %q mode %v", b, fi.Mode())
		}
		// replacing an existing file works, and a stale tmp is cleared
		if err := os.WriteFile(p+".tmp", []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeRootOnly(p, "two"); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err == nil {
		t.Fatal("chown to root as non-root: want error")
	}
	if _, serr := os.Stat(p); serr == nil {
		t.Error("final file exists after failure")
	}
	if _, serr := os.Stat(p + ".tmp"); serr == nil {
		t.Error("tmp file left behind")
	}
}

func TestHasSystemd(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if hasSystemd() {
		t.Error("empty PATH: no systemd")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if !hasSystemd() {
		t.Error("systemctl on PATH: want true")
	}
}

type fakeReg struct {
	fails int
	calls int
}

func (f *fakeReg) Migrate(context.Context) error {
	f.calls++
	if f.calls <= f.fails {
		return errors.New("not yet")
	}
	return nil
}

func TestMigrateWhenUp(t *testing.T) {
	cfg := kernel.Config{DB: kernel.DBMariaDB, DataDir: "/d"}
	if err := migrateWhenUp(t.Context(), &fakeReg{}, cfg); err != nil {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := migrateWhenUp(ctx, &fakeReg{fails: 99}, cfg); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if err := migrateWhenUp(t.Context(), &fakeReg{fails: 1}, cfg); err != nil {
		t.Errorf("retry: %v", err) // waits one 2s tick
	}
}

func fakeBin(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
}

func TestDeployStack(t *testing.T) {
	dir := t.TempDir()
	fakeBin(t, "docker", "echo \"$@\"; cat\n")
	var out bytes.Buffer
	if err := deployStack(t.Context(), &out, dir, []byte("stack: yml\n")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "stack deploy --prune -c - colony") || !strings.Contains(got, "stack: yml") {
		t.Errorf("docker saw %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "stack.yml")); string(b) != "stack: yml\n" {
		t.Errorf("stack.yml = %q", b)
	}
	fakeBin(t, "docker", "exit 3\n")
	if err := deployStack(t.Context(), &out, dir, nil); err == nil || !strings.Contains(err.Error(), "docker stack deploy") {
		t.Errorf("failing docker: %v", err)
	}
	if err := deployStack(t.Context(), &out, filepath.Join(dir, "none"), nil); err == nil {
		t.Error("missing data dir: want error")
	}
}

func TestInstallAgentWithoutSystemd(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if err := installAgent(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no systemd") || !strings.Contains(out.String(), " agent\" as root") {
		t.Errorf("out = %q", out.String())
	}
}

func TestCheckDBExternal(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("x"), 0o644)
	for _, ok := range []kernel.DBExternal{
		{},
		{Host: "db.abc.eu-west-1.rds.amazonaws.com", User: "colony", Port: 5432, CAFile: ca},
		{Host: "10.0.0.5", User: "postgres"},
		{Host: "h", User: "u", CAFile: ca, Auth: kernel.DBAuthAWSIAM},
	} {
		if err := checkDBExternal(ok, kernel.DBPostgres); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for want, bad := range map[string]kernel.DBExternal{
		"--db-host":                            {Host: "a b", User: "u"},
		"--db-host ":                           {Host: "", User: "u"},
		"--db-user":                            {Host: "h"},
		"--db-user ":                           {Host: "h", User: "x'y"},
		"--db-port":                            {Host: "h", User: "u", Port: 70000},
		"--db-ca-file":                         {Host: "h", User: "u", CAFile: "/nonexistent/ca.pem"},
		"--db-auth \"password\": want aws-iam": {Host: "h", User: "u", CAFile: ca, Auth: "password"},
		"--db-auth aws-iam needs --db-ca-file": {Host: "h", User: "u", Auth: kernel.DBAuthAWSIAM},
	} {
		if err := checkDBExternal(bad, kernel.DBPostgres); err == nil || !strings.HasPrefix(err.Error(), strings.TrimSpace(want)) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if err := checkDBExternal(kernel.DBExternal{Host: "h", User: "u", CAFile: ca, Auth: kernel.DBAuthAWSIAM}, kernel.DBMariaDB); err == nil || !strings.Contains(err.Error(), "needs --db postgres") {
		t.Errorf("MariaDB with tokens: %v", err)
	}
}
