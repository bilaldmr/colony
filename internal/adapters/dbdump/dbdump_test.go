package dbdump

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bilaldmr/colony/internal/kernel"
)

type fakeJobs struct {
	cmds [][]string
	exit int
	out  string
	err  error
}

func (f *fakeJobs) DBJob(_ context.Context, cmd []string, out io.Writer) (int, error) {
	f.cmds = append(f.cmds, cmd)
	io.WriteString(out, f.out)
	return f.exit, f.err
}

// script returns the single sh -c script run, failing on anything else.
func (f *fakeJobs) script(t *testing.T) string {
	t.Helper()
	if len(f.cmds) != 1 || len(f.cmds[0]) != 3 || f.cmds[0][0] != "sh" || f.cmds[0][1] != "-c" {
		t.Fatalf("cmds %q", f.cmds)
	}
	s := f.cmds[0][2]
	if strings.Count(s, "$(cat /run/secrets/colony_db_root)") != 1 {
		t.Errorf("secret not read from /run/secrets: %s", s)
	}
	if strings.Contains(s, "--password") || strings.Contains(s, " -p") {
		t.Errorf("password on the command line: %s", s)
	}
	return s
}

func TestNew(t *testing.T) {
	j := &fakeJobs{}
	if _, ok := New(kernel.DBPostgres, j).(Postgres); !ok {
		t.Error("postgres")
	}
	for _, e := range []string{kernel.DBMariaDB, ""} {
		if _, ok := New(e, j).(MariaDB); !ok {
			t.Errorf("%q", e)
		}
	}
}

func TestScripts(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		run  func(Jobs) error
		want string
	}{
		{
			"mariadb dump", func(j Jobs) error { return MariaDB{j}.Dump(ctx, "site_a", ".tmp-1f") },
			`MYSQL_PWD="$(cat /run/secrets/colony_db_root)" || exit 1; export MYSQL_PWD; mariadb-dump -h"$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -u"$COLONY_DB_USER" ${COLONY_DB_CA:+--ssl-ca="$COLONY_DB_CA"} --single-transaction site_a > /backups/.tmp-1f/db.sql`,
		},
		{
			"mariadb load", func(j Jobs) error { return MariaDB{j}.Load(ctx, "site_a", "cb_x", "d1") },
			`MYSQL_PWD="$(cat /run/secrets/colony_db_root)" || exit 1; export MYSQL_PWD; mariadb -h"$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -u"$COLONY_DB_USER" ${COLONY_DB_CA:+--ssl-ca="$COLONY_DB_CA"} -e "DROP DATABASE IF EXISTS site_a; CREATE DATABASE site_a CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci" && mariadb -h"$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -u"$COLONY_DB_USER" ${COLONY_DB_CA:+--ssl-ca="$COLONY_DB_CA"} site_a < /backups/d1/db.sql`,
		},
		{
			"postgres dump", func(j Jobs) error { return Postgres{j}.Dump(ctx, "site_a", "d1") },
			`PGPASSWORD="$(cat /run/secrets/colony_db_root)" || exit 1; export PGPASSWORD; pg_dump --no-owner --no-privileges -U "$COLONY_DB_USER" -h "$COLONY_DB_HOST" --port="$COLONY_DB_PORT" site_a > /backups/d1/db.sql`,
		},
		{
			"postgres load", func(j Jobs) error { return Postgres{j}.Load(ctx, "site_a", "cb_x", "d1") },
			`PGPASSWORD="$(cat /run/secrets/colony_db_root)" || exit 1; export PGPASSWORD; psql -v ON_ERROR_STOP=1 -U "$COLONY_DB_USER" -h "$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -d postgres` +
				` -c 'DROP DATABASE IF EXISTS "site_a" WITH (FORCE)' -c 'CREATE DATABASE "site_a" OWNER "cb_x" ENCODING '"'UTF8'"` +
				` -c 'REVOKE ALL ON DATABASE "site_a" FROM PUBLIC' && PGOPTIONS='-c role=cb_x' psql -v ON_ERROR_STOP=1 -U "$COLONY_DB_USER" -h "$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -d site_a -f /backups/d1/db.sql`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &fakeJobs{out: "noise"}
			if err := tc.run(j); err != nil {
				t.Fatal(err)
			}
			if s := j.script(t); s != tc.want {
				t.Errorf("script\n got %s\nwant %s", s, tc.want)
			}
			// Unsafe names never reach the shell.
			for _, bad := range []string{"site_a; rm -rf /", "Site", "a b", "../x", "$(id)", "", "x'y", `x"y`} {
				j := &fakeJobs{}
				var err error
				switch {
				case strings.HasSuffix(tc.name, "dump"):
					err = MariaDB{j}.Dump(ctx, bad, "d")
					if err == nil {
						err = Postgres{j}.Dump(ctx, "d", bad)
					}
				default:
					err = Postgres{j}.Load(ctx, "d", bad, "d")
					if err == nil {
						err = MariaDB{j}.Load(ctx, "d", "u", bad)
					}
				}
				if err == nil || !strings.Contains(err.Error(), "invalid name") || len(j.cmds) != 0 {
					t.Errorf("%q: err %v, cmds %q", bad, err, j.cmds)
				}
			}
		})
	}
}

func TestRunFailures(t *testing.T) {
	ctx := t.Context()
	j := &fakeJobs{exit: 2, out: "  access denied\n"}
	err := MariaDB{j}.Dump(ctx, "site_a", "d")
	if err == nil || err.Error() != "mariadb-dump (access denied): exited with status 2" {
		t.Errorf("exit: %v", err)
	}
	boom := errors.New("no such service")
	j = &fakeJobs{err: boom}
	err = Postgres{j}.Load(ctx, "site_a", "cb_a", "d")
	if !errors.Is(err, boom) || err.Error() != "database restore: no such service" {
		t.Errorf("job error: %v", err)
	}
	j = &fakeJobs{out: "fine"}
	if err := (Postgres{j}).Dump(ctx, "site_a", "d"); err != nil {
		t.Errorf("success with output: %v", err)
	}
}

func TestValidate(t *testing.T) {
	big := strings.Repeat("INSERT INTO t VALUES (1);\n", 200)
	fsys := fstest.MapFS{
		"my":       {Data: []byte(big + "-- Dump completed on 2026-12-05 10:00:00\n")},
		"my-short": {Data: []byte("-- Dump completed on x")},
		"my-trunc": {Data: []byte(big)},
		"my-early": {Data: []byte("-- Dump completed on x\n" + big)},
		"pg":       {Data: []byte(big + "--\n-- PostgreSQL database dump complete\n--\n\n\\unrestrict abc\n\n")},
		"empty":    {},
		"dir/x":    {},
	}
	my, pg := MariaDB{}, Postgres{}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Error(err)
		}
	}
	incomplete := func(err error) {
		t.Helper()
		if err == nil || !strings.HasPrefix(err.Error(), "incomplete dump") {
			t.Errorf("want incomplete, got %v", err)
		}
	}
	ok(my.Validate(fsys, "my"))
	ok(my.Validate(fsys, "my-short"))
	incomplete(my.Validate(fsys, "my-trunc"))
	// The trailer must be in the tail, not anywhere.
	incomplete(my.Validate(fsys, "my-early"))
	ok(pg.Validate(fsys, "pg"))
	incomplete(pg.Validate(fsys, "my-trunc"))
	incomplete(pg.Validate(fsys, "empty"))

	if err := my.Validate(fsys, "none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if err := pg.Validate(fsys, "dir"); err == nil {
		t.Error("directory: want error")
	}
	if err := pg.Validate(noReaderAt{fsys}, "pg"); err == nil {
		t.Error("no ReadAt: want error")
	}
	if err := pg.Validate(badStat{fsys}, "pg"); err == nil {
		t.Error("stat: want error")
	}
	if err := pg.Validate(badReadAt{fsys}, "pg"); err == nil {
		t.Error("read: want error")
	}
}

// noReaderAt hides ReadAt; badStat and badReadAt make them fail.
type noReaderAt struct{ fs.FS }

func (n noReaderAt) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	return struct{ fs.File }{f}, err
}

type badStat struct{ fs.FS }

type statFails struct{ fs.File }

func (statFails) Stat() (fs.FileInfo, error) { return nil, errors.New("stat") }

func (b badStat) Open(name string) (fs.File, error) {
	f, err := b.FS.Open(name)
	return statFails{f}, err
}

type badReadAt struct{ fs.FS }

type readAtFails struct{ fs.File }

func (readAtFails) ReadAt([]byte, int64) (int, error) { return 0, errors.New("read") }

func (b badReadAt) Open(name string) (fs.File, error) {
	f, err := b.FS.Open(name)
	return readAtFails{f}, err
}
