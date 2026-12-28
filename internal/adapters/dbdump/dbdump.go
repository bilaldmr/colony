// Package dbdump dumps and loads site databases with the engine's own
// client tools, run as DB jobs in the image of the colony_db service.
package dbdump

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"regexp"
	"strconv"
	"strings"

	"github.com/bilaldmr/colony/internal/backup"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Jobs runs a command in the database's client image with <DataDir>/backups
// mounted at /backups, the admin password secret (kernel.DBRootSecret) under
// /run/secrets, and the server in COLONY_DB_HOST, COLONY_DB_PORT and
// COLONY_DB_USER (plus COLONY_DB_CA and libpq's PGSSL* for verified TLS).
// Satisfied by adapters/swarm.
type Jobs interface {
	DBJob(ctx context.Context, cmd []string, out io.Writer) (exit int, err error)
}

// New returns the Dumper of engine.
func New(engine string, jobs Jobs) backup.Dumper {
	if engine == kernel.DBPostgres {
		return Postgres{jobs}
	}
	return MariaDB{jobs}
}

// secret reads the root password inside the job's shell, so it is in neither
// the job spec, the logs, nor any process's argv. A job without the secret
// stops there rather than trying an empty password.
const secret = `"$(cat /run/secrets/` + kernel.DBRootSecret + `)" || exit 1; `

func file(dir string) string { return "/backups/" + dir + "/db.sql" }

// identRE matches site_x / cb_x database names and the .tmp-<hex> stage dirs.
var identRE = regexp.MustCompile(`^\.?[a-z][a-z0-9_-]{0,63}$`)

// run runs script with sh -c as a DB job. Its output goes into the error.
func run(ctx context.Context, jobs Jobs, what, script string, idents ...string) error {
	// Names go into shell and SQL text unquoted for the shell: allow only
	// plain identifiers (site_x, cb_x, stage dirs), whatever the caller checked.
	for _, s := range idents {
		if !identRE.MatchString(s) {
			return errors.New(what + ": invalid name " + strconv.Quote(s))
		}
	}
	var out bytes.Buffer
	exit, err := jobs.DBJob(ctx, []string{"sh", "-c", script}, &out)
	if err == nil && exit != 0 {
		err = errors.New("exited with status " + strconv.Itoa(exit))
	}
	if err != nil && out.Len() > 0 {
		what += " (" + strings.TrimSpace(out.String()) + ")"
	}
	return errs.Wrap(what, err)
}

// tailHas reports an error unless the last n bytes of name in fsys contain marker.
func tailHas(fsys fs.FS, name string, n int64, marker string) error {
	f, err := fsys.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	ra, ok := f.(io.ReaderAt)
	if !ok || fi.IsDir() {
		return errors.New(name + ": not a readable dump file")
	}
	tail := make([]byte, min(fi.Size(), n))
	if _, err := ra.ReadAt(tail, fi.Size()-int64(len(tail))); err != nil {
		return err
	}
	if !bytes.Contains(tail, []byte(marker)) {
		return errors.New("incomplete dump: no \"" + marker + "\" trailer")
	}
	return nil
}

// MariaDB uses mariadb-dump and mariadb as the admin.
type MariaDB struct{ Jobs Jobs }

const (
	myEnv = "MYSQL_PWD=" + secret + "export MYSQL_PWD; "
	my    = `-h"$COLONY_DB_HOST" --port="$COLONY_DB_PORT" -u"$COLONY_DB_USER" ${COLONY_DB_CA:+--ssl-ca="$COLONY_DB_CA"}`
)

func (m MariaDB) Dump(ctx context.Context, db, dir string) error {
	return run(ctx, m.Jobs, "mariadb-dump", myEnv+"mariadb-dump "+my+" --single-transaction "+db+" > "+file(dir), db, dir)
}

// Load re-creates db and loads the dump as the admin. The codebase user's grant
// is on the name, so it survives the re-creation.
func (m MariaDB) Load(ctx context.Context, db, _, dir string) error {
	return run(ctx, m.Jobs, "database restore", myEnv+"mariadb "+my+` -e "DROP DATABASE IF EXISTS `+db+`; CREATE DATABASE `+db+
		` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci" && mariadb `+my+" "+db+" < "+file(dir), db, dir)
}

func (MariaDB) Validate(fsys fs.FS, name string) error {
	return tailHas(fsys, name, 100, "-- Dump completed on")
}

// Postgres uses pg_dump and psql as the admin; TLS settings come from PGSSL*.
type Postgres struct{ Jobs Jobs }

const (
	pgEnv  = "PGPASSWORD=" + secret + "export PGPASSWORD; "
	pgConn = `-U "$COLONY_DB_USER" -h "$COLONY_DB_HOST" --port="$COLONY_DB_PORT"`
)

const pg = "-v ON_ERROR_STOP=1 " + pgConn

// Dump writes a plain SQL dump without owners and grants: Load gives every
// object to the codebase role.
func (p Postgres) Dump(ctx context.Context, db, dir string) error {
	return run(ctx, p.Jobs, "pg_dump", pgEnv+"pg_dump --no-owner --no-privileges "+pgConn+" "+db+" > "+file(dir), db, dir)
}

// Load re-creates db owned by user and loads the dump as that role, so every
// object it creates is owned by user.
func (p Postgres) Load(ctx context.Context, db, user, dir string) error {
	return run(ctx, p.Jobs, "database restore", pgEnv+"psql "+pg+" -d postgres"+
		` -c 'DROP DATABASE IF EXISTS "`+db+`" WITH (FORCE)'`+
		` -c 'CREATE DATABASE "`+db+`" OWNER "`+user+`" ENCODING '"'UTF8'"`+
		` -c 'REVOKE ALL ON DATABASE "`+db+`" FROM PUBLIC'`+
		" && PGOPTIONS='-c role="+user+"' psql "+pg+" -d "+db+" -f "+file(dir), db, user, dir)
}

// Validate looks for pg_dump's trailer in the last 1 KiB: PostgreSQL 18 (and
// 17.6) write an \unrestrict line after it.
func (Postgres) Validate(fsys fs.FS, name string) error {
	return tailHas(fsys, name, 1024, "-- PostgreSQL database dump complete")
}
