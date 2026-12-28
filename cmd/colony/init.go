package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bilaldmr/colony/internal/adapters/agecrypt"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/stack"
	"github.com/spf13/cobra"
)

const (
	mysqlUID    = 999 // mysql user of the mariadb image
	postgresUID = 70  // postgres user of the postgres alpine image
	wwwDataGID  = 33
	dnsToken    = "colony_dns_token"
	dbRootName  = kernel.DBRootSecret
	registryRO  = kernel.RegistryROSecret
	registryUsr = kernel.RegistryUser
)

func newInitCmd() *cobra.Command {
	var cfg kernel.Config
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Set up the Swarm, the base stack (Traefik, database) and the registry; safe to re-run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInit(cmd.Context(), cmd.OutOrStdout(), cfg)
		},
	}
	f := cmd.Flags()
	f.StringVar(&cfg.BaseDomain, "base-domain", "", "every site gets <site>.<base-domain> (required)")
	f.StringVar(&cfg.ACMEEmail, "acme-email", "", "Let's Encrypt account email (required)")
	f.StringVar(&cfg.DNSProvider, "dns-provider", "", "use DNS-01 with this provider (v1: cloudflare) instead of HTTP-01")
	f.StringVar(&cfg.DataDir, "data-dir", kernel.DefaultDataDir, "host data directory")
	f.StringArrayVar(&cfg.BackupRecipients, "backup-recipient", nil, "post-quantum age public key (age1pq1..., from age-keygen -pq) backups are encrypted to; repeatable; required on the first init, kept on re-runs")
	f.StringArrayVar(&cfg.TrustedProxies, "trusted-proxy", nil, "CIDR or address of a CDN or proxy in front of Traefik (CloudFront, Cloudflare) whose X-Forwarded-For is believed; comma-separated or repeatable; kept on re-runs, --trusted-proxy '' clears")
	f.StringVar(&cfg.DB, "db", "", "database engine: mariadb (default) or postgres; fixed after the first init")
	x := &cfg.DBExternal
	f.StringVar(&x.Host, "db-host", "", "a managed database server (RDS, Cloud SQL, Azure) instead of the stack's; write its admin password to "+rootPWPath()+" first; fixed after the first init")
	f.IntVar(&x.Port, "db-port", 0, "port of --db-host (default: the engine's)")
	f.StringVar(&x.User, "db-user", "", "admin user of --db-host: creates databases and users (the RDS master user, for one)")
	f.StringVar(&x.CAFile, "db-ca-file", "", "CA bundle that verifies --db-host's TLS certificate (the RDS bundle, for one)")
	f.StringVar(&x.Auth, "db-auth", "", "sign-in to --db-host: the password in "+rootPWPath()+" (default), or "+kernel.DBAuthAWSIAM+" (RDS IAM tokens from the instance role, no password; PostgreSQL, needs --db-ca-file)")
	f.StringVar(&x.Image, "db-image", "", "client tools for dumps of --db-host (default: "+kernel.DBImage(kernel.DBMariaDB)+" or "+kernel.DBImage(kernel.DBPostgres)+")")
	_ = cmd.MarkFlagRequired("base-domain")
	_ = cmd.MarkFlagRequired("acme-email")
	return cmd
}

func runInit(ctx context.Context, out io.Writer, cfg kernel.Config) (err error) {
	if geteuid() != 0 {
		return errors.New("colony init must run as root (it creates the colony group, directories and /etc/colony)")
	}
	if cfg.BaseDomain, err = kernel.NormalizeHost(cfg.BaseDomain); err != nil {
		return err
	}
	// A re-run keeps the engine and reuses the root password of the config.
	old, err := kernel.LoadConfig(cfgPath)
	switch {
	case err == nil:
		if old.Kubernetes != (kernel.Kubernetes{}) {
			return errors.New(cfgPath + " runs colony on Kubernetes: the Helm chart sets it up (colony cluster-init)")
		}
		if cfg.DB == "" { // a re-run without --db keeps the engine
			cfg.DB = old.DB
		}
		if old.DB != cfg.DB {
			return errors.New(cfgPath + " uses --db " + old.DB + ": the database engine cannot change after init")
		}
		if len(cfg.BackupRecipients) == 0 {
			cfg.BackupRecipients = old.BackupRecipients
		}
		if cfg.TrustedProxies == nil {
			cfg.TrustedProxies = old.TrustedProxies
		}
		if cfg.DBExternal == (kernel.DBExternal{}) {
			cfg.DBExternal = old.DBExternal
		}
		if (old.DBExternal.Host == "") != (cfg.DBExternal.Host == "") {
			return errors.New(cfgPath + ": the database cannot move between the stack and --db-host after init")
		}
		cfg.BackupS3, cfg.BackupAzure = old.BackupS3, old.BackupAzure // set in config.yaml, kept on re-runs
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if cfg.DB == "" {
		cfg.DB = kernel.DBMariaDB
	}
	if err := agecrypt.Check(cfg.BackupRecipients); err != nil {
		return err
	}
	if err := checkDBExternal(cfg.DBExternal, cfg.DB); err != nil {
		return err
	}
	if cfg.TrustedProxies, err = kernel.ParseProxies(cfg.TrustedProxies); err != nil {
		return err
	}
	stackFile, err := stack.RenderStack(stack.StackParams{
		DataDir: cfg.DataDir, ACMEEmail: cfg.ACMEEmail, DNSProvider: cfg.DNSProvider,
		DB: cfg.DB, DBImage: kernel.DBImage(cfg.DB), ExternalDB: cfg.Database().External(),
		TrustedProxies: strings.Join(cfg.TrustedProxies, ","),
	})
	if err != nil {
		return err
	}
	cfg.DataDir = filepath.Clean(cfg.DataDir)

	// 1. Swarm, DNS token, networks.
	orch, err := newOrch(cfg)
	if err != nil {
		return err
	}
	if err := prepareSwarm(ctx, orch, cfg.DNSProvider); err != nil {
		return err
	}

	// 2. Group and directories.
	gid, err := makeDirs(ctx, cfg)
	if err != nil {
		return err
	}

	// 3. Secrets. Secrets created by this run are removed again if a later
	// step fails, so the next run does not find a secret whose value it
	// cannot read back.
	var created []string
	defer func() {
		if err != nil {
			for _, s := range created {
				_ = orch.RemoveSecret(context.WithoutCancel(ctx), s)
			}
		}
	}()
	if err = os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	if cfg.DBExternal.Auth == "" {
		var made bool
		if made, err = ensureRootPW(ctx, orch, cfg); err != nil {
			return err
		}
		if made {
			created = append(created, dbRootName)
		}
	} else if err = orch.RemoveSecret(ctx, dbRootName); err != nil {
		// With tokens there is no password to keep: drop one from before.
		return err
	}
	roPW := kernel.RandomHex(32)
	roCreated, err := orch.EnsureSecret(ctx, registryRO, []byte(roPW))
	if err != nil {
		return err
	}
	if roCreated {
		created = append(created, registryRO)
	}

	// 4. Config (no secrets), readable by group colony.
	if err = kernel.SaveConfig(cfgPath, cfg); err != nil {
		return err
	}
	if err = chown(cfgPath, 0, gid); err != nil {
		return err
	}

	// 5. Base stack; the rendered file is kept for the operator to read.
	if err = deployStack(ctx, out, cfg.DataDir, stackFile); err != nil {
		return err
	}

	// 6. Registry over the socket.
	reg, err := openStoreFn(cfg)
	if err != nil {
		return err
	}
	defer reg.Close()
	io.WriteString(out, "waiting for the database...\n")
	if err = prepareRegistry(ctx, reg, cfg, roCreated, roPW); err != nil {
		return err
	}

	// 7. colony.yml from the registry (empty on a fresh install).
	a, err := wire(cfg, reg, orch)
	if err != nil {
		return err
	}
	if err = a.routes.Sync(ctx); err != nil {
		return err
	}
	// 8. The agent, for non-root users.
	if err = installAgent(ctx, out); err != nil {
		return err
	}
	keep := "Back up " + rootPWPath() + " somewhere safe, off this host.\n"
	if cfg.DBExternal.Auth != "" {
		keep = "No database password: the admin signs in with " + cfg.DBExternal.Auth + " tokens.\n"
	}
	io.WriteString(out, "colony is ready. Point a wildcard DNS record *."+cfg.BaseDomain+" at this host, then run colony codebase add.\n"+
		keep+
		"Non-root users: usermod -aG colony,colony-ops <user> (or colony-viewer, colony-admin); they run colony through the agent.\n")
	return nil
}

// prepareRegistry migrates the registry once the database answers and lets
// the read-only registry user (the drop-ins') read it; created means its
// password is new.
func prepareRegistry(ctx context.Context, reg interface {
	Migrate(context.Context) error
	EnsureUser(ctx context.Context, user, password string) error
	GrantRegistryRead(ctx context.Context, user string) error
}, cfg kernel.Config, created bool, password string,
) error {
	if err := migrateWhenUp(ctx, reg, cfg); err != nil {
		return err
	}
	if created {
		if err := reg.EnsureUser(ctx, registryUsr, password); err != nil {
			return err
		}
	}
	return reg.GrantRegistryRead(ctx, registryUsr)
}

// ensureRootPW makes sure the admin password is in db_root and in the
// colony_db_root secret (which DB jobs read): generated for the stack
// database, written by the operator for a managed one. It reports whether it
// created the secret.
func ensureRootPW(ctx context.Context, orch interface {
	EnsureSecret(ctx context.Context, name string, value []byte) (bool, error)
}, cfg kernel.Config,
) (bool, error) {
	rootPW, err := readRootPW()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	known := rootPW != ""
	if !known && cfg.Database().External() {
		return false, errors.New("write the password of " + cfg.DBExternal.User + "@" + cfg.DBExternal.Host + " to " + rootPWPath() + " (root, mode 0400), then re-run init")
	}
	if rootPW == "" {
		rootPW = kernel.RandomHex(32)
	}
	ok, err := orch.EnsureSecret(ctx, dbRootName, []byte(rootPW))
	if err != nil {
		return false, err
	}
	if !ok && !known {
		return false, errors.New("secret " + dbRootName + " exists but " + rootPWPath() + " is missing: restore it from your backup, or remove the secret and the colony_" + cfg.DB + " volume to start over")
	}
	// Root-only, written before anything uses it; the config never holds it.
	return ok, writeRootOnly(rootPWPath(), rootPW)
}
