package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// makeDirs creates group colony and the data directories with their owners and modes.
func makeDirs(ctx context.Context, cfg kernel.Config) (gid int, err error) {
	// colony may reach the agent socket; the role groups say what a member may run.
	for _, grp := range []string{"colony", "colony-viewer", "colony-ops", "colony-admin"} {
		if b, err := command(ctx, "groupadd", "-f", grp).CombinedOutput(); err != nil {
			return 0, errors.New("groupadd " + grp + ": " + err.Error() + ": " + string(b))
		}
	}
	g, err := lookupGroup("colony")
	if err != nil {
		return 0, err
	}
	gid, err = strconv.Atoi(g.Gid)
	if err != nil {
		return 0, err
	}
	dbUID := mysqlUID
	if cfg.DB == kernel.DBPostgres {
		dbUID = postgresUID
	}
	return gid, dataDirs(cfg.DataDir, dbUID)
}

// dataDirs makes the data directory's layout; dbsock, the stack database's
// socket, belongs to sockUID (-1: no stack database, no dbsock).
func dataDirs(dataDir string, sockUID int) error {
	for _, d := range []struct {
		path     string
		mode     fs.FileMode
		uid, gid int
	}{
		{"", 0o755, 0, 0},
		{"dbsock", 0o750, sockUID, 0}, // the database socket; only root (colony) connects
		// group www-data: the Drupal containers (uid/gid 33) write here
		{"files", os.ModeSetgid | 0o775, 0, wwwDataGID},
		{"private", os.ModeSetgid | 0o770, 0, wwwDataGID}, // no one else on the host may look in
		{"tmp", os.ModeSetgid | 0o770, 0, wwwDataGID},     // Drupal's temporary files, per site

		{"backups", 0o700, 0, 0}, // encrypted archives; root only
		{"traefik", 0o755, 0, 0},
		{"traefik/dynamic", 0o755, 0, 0}, // colony.yml: only root may change routing
	} {
		if d.uid < 0 {
			continue
		}
		p := filepath.Join(dataDir, d.path)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
		if err := chown(p, d.uid, d.gid); err != nil {
			return err
		}
		if err := chmod(p, d.mode); err != nil {
			return err
		}
	}
	return nil
}

// deployStack writes the rendered stack to <dataDir>/stack.yml for the
// operator to read and deploys it as stack colony.
func deployStack(ctx context.Context, out io.Writer, dataDir string, stackFile []byte) error {
	if err := os.WriteFile(filepath.Join(dataDir, "stack.yml"), stackFile, 0o644); err != nil {
		return err
	}
	// --prune removes services a newer stack file no longer has.
	dep := command(ctx, "docker", "stack", "deploy", "--prune", "-c", "-", "colony")
	dep.Stdin, dep.Stdout, dep.Stderr = bytes.NewReader(stackFile), out, os.Stderr
	return errs.Wrap("docker stack deploy", dep.Run())
}

// checkDBExternal checks --db-host and its flags; zero is the stack's database.
func checkDBExternal(x kernel.DBExternal, engine string) error {
	if x == (kernel.DBExternal{}) {
		return nil
	}
	switch {
	case x.Host == "" || strings.ContainsAny(x.Host, " /'\"\\`$;"):
		return errors.New("--db-host " + strconv.Quote(x.Host) + " must be a host name or address")
	case x.User == "" || strings.ContainsAny(x.User, " '\"\\`$;"):
		return errors.New("--db-user " + strconv.Quote(x.User) + " is required, without spaces or quotes")
	case x.Port < 0 || x.Port > 65535:
		return errors.New("--db-port " + strconv.Itoa(x.Port) + " is out of range")
	case x.Auth != "" && x.Auth != kernel.DBAuthAWSIAM:
		return errors.New("--db-auth " + strconv.Quote(x.Auth) + ": want " + kernel.DBAuthAWSIAM + " or nothing")
	case x.Auth != "" && engine != kernel.DBPostgres:
		return errors.New("--db-auth " + x.Auth + " needs --db postgres")
	case x.Auth != "" && x.CAFile == "":
		// A token sent over unverified TLS could be read in transit and used.
		return errors.New("--db-auth " + x.Auth + " needs --db-ca-file")
	}
	if x.CAFile != "" {
		if _, err := os.Stat(x.CAFile); err != nil {
			return errs.Wrap("--db-ca-file", err)
		}
	}
	return nil
}

// migrateWhenUp retries the registry migration until the database answers,
// for up to 5 minutes.
func migrateWhenUp(ctx context.Context, reg interface{ Migrate(context.Context) error }, cfg kernel.Config) error {
	deadline := time.Now().Add(migrateTimeout)
	for {
		err := reg.Migrate(ctx)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			where := "over its socket in " + filepath.Join(cfg.DataDir, "dbsock")
			if db := cfg.Database(); db.External() {
				where = "at " + db.Host + ":" + strconv.Itoa(db.Port)
			}
			return errs.Wrap(cfg.DB+" not reachable "+where, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(migrateRetry):
		}
	}
}

// prepareSwarm makes this node a Swarm manager, checks the DNS token secret
// DNS-01 needs, and creates the overlay networks.
func prepareSwarm(ctx context.Context, orch hostOrchestrator, dnsProvider string) error {
	if err := orch.EnsureSwarm(ctx); err != nil {
		return err
	}
	if dnsProvider != "" {
		ok, err := orch.SecretExists(ctx, dnsToken)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("the Swarm secret " + dnsToken + " is missing; create it with your Cloudflare API token, then re-run init:\n  printf '%s' \"$TOKEN\" | docker secret create " + dnsToken + " -")
		}
	}
	for _, n := range []string{"colony-edge", "colony-db"} {
		if err := orch.EnsureNetwork(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// writeRootOnly writes value to path as a root-owned 0400 file, atomically.
func writeRootOnly(path, value string) error {
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, value+"\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = chown(tmp, 0, 0)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

var agentUnit = "/etc/systemd/system/colony-agent.service"

// installAgent writes and (re)starts the colony-agent systemd unit, through
// which users of the role groups run colony without root.
func installAgent(ctx context.Context, out io.Writer) error {
	exe, err := executable()
	if err != nil {
		return err
	}
	if exe, err = evalSymlinks(exe); err != nil {
		return err
	}
	if !hasSystemd() {
		io.WriteString(out, "no systemd: run \""+exe+" agent\" as root under your service manager for non-root use.\n")
		return nil
	}
	unit := `[Unit]
Description=Colony agent (colony commands for non-root users, by role)
After=docker.service
Requires=docker.service

[Service]
ExecStart=` + exe + ` agent --config ` + cfgPath + `
Group=colony
RuntimeDirectory=colony
RuntimeDirectoryMode=0750
LogsDirectory=colony
LogsDirectoryMode=0700
Restart=on-failure
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=read-only
ProtectSystem=full
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes

[Install]
WantedBy=multi-user.target
`
	if err := os.WriteFile(agentUnit, []byte(unit), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "colony-agent"}, {"restart", "colony-agent"}} {
		if b, err := command(ctx, "systemctl", args...).CombinedOutput(); err != nil {
			return errors.New("systemctl " + strings.Join(args, " ") + ": " + err.Error() + ": " + string(b))
		}
	}
	return nil
}

func hasSystemd() bool {
	_, err := lookPath("systemctl")
	return err == nil
}
