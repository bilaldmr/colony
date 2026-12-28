package dbdump

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
)

// TestShellScripts writes every shell script colony runs in a container (the
// dump jobs, the cron loops) to $COLONY_SHELL_DIR, for make shellcheck. A new
// sh -c script belongs here too.
func TestShellScripts(t *testing.T) {
	dir := os.Getenv("COLONY_SHELL_DIR")
	if dir == "" {
		t.Skip("make shellcheck sets COLONY_SHELL_DIR")
	}
	var scripts [][]string
	ctx := t.Context()
	for _, job := range []func(Jobs) error{
		func(j Jobs) error { return MariaDB{j}.Dump(ctx, "cb_a", "blog") },
		func(j Jobs) error { return MariaDB{j}.Load(ctx, "cb_a", "cb_a", "blog") },
		func(j Jobs) error { return Postgres{j}.Dump(ctx, "cb_a", "blog") },
		func(j Jobs) error { return Postgres{j}.Load(ctx, "cb_a", "cb_a", "blog") },
	} {
		f := &fakeJobs{}
		if err := job(f); err != nil {
			t.Fatal(err)
		}
		scripts = append(scripts, f.cmds...)
	}
	for _, name := range []string{"drupal", "wordpress", "dotnet"} {
		rt, err := kernel.RuntimeNamed(name)
		if err != nil {
			t.Fatal(err)
		}
		scripts = append(scripts, kernel.CronLoop(rt, 5*time.Minute))
	}
	for i, cmd := range scripts {
		if len(cmd) != 3 || cmd[0] != "sh" || cmd[1] != "-c" {
			t.Fatalf("not an sh -c script: %q", cmd)
		}
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)+".sh"), []byte(cmd[2]+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
