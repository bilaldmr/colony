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
	"github.com/bilaldmr/colony/internal/adapters/azstore"
	"github.com/bilaldmr/colony/internal/adapters/dbdump"
	"github.com/bilaldmr/colony/internal/adapters/k8s"
	"github.com/bilaldmr/colony/internal/adapters/localfs"
	"github.com/bilaldmr/colony/internal/adapters/rdsauth"
	"github.com/bilaldmr/colony/internal/adapters/s3store"
	"github.com/bilaldmr/colony/internal/adapters/sqldb"
	"github.com/bilaldmr/colony/internal/adapters/swarm"
	"github.com/bilaldmr/colony/internal/adapters/traefik"
	"github.com/bilaldmr/colony/internal/backup"
	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/deploy"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
	"github.com/bilaldmr/colony/internal/routing"
	"github.com/bilaldmr/colony/internal/secret"
	"github.com/bilaldmr/colony/internal/site"
)

// app is the wired application: one service per module.
type app struct {
	codebases *codebase.Service
	sites     *site.Service
	deploys   *deploy.Service
	backups   *backup.Service
	routes    *routing.Service
	secrets   *secret.Service
}

// orchestrator is every port the Swarm adapter fills.
type orchestrator interface {
	codebase.Orchestrator
	site.Runner
	deploy.Images
	dbdump.Jobs
	secret.Store
}

// hostOrchestrator is orchestrator plus what init needs on the host.
type hostOrchestrator interface {
	orchestrator
	EnsureSwarm(ctx context.Context) error
	SecretExists(ctx context.Context, name string) (bool, error)
	EnsureNetwork(ctx context.Context, name string) error
}

var (
	_ hostOrchestrator = (*swarm.Orchestrator)(nil)
	_ orchestrator     = (*k8s.Orchestrator)(nil)
)

// wire builds the modules on top of the registry and the orchestrator.
func wire(cfg kernel.Config, store *sqldb.Store, orch orchestrator) (app, error) {
	crypt, err := agecrypt.New(cfg.BackupRecipients)
	if err != nil {
		return app{}, err
	}
	files := localfs.New(cfg.DataDir)
	cbs := &codebase.Service{Repo: store, Users: store, Orch: orch, Lock: store, Storage: files, Engine: cfg.DB}
	sites := &site.Service{
		Repo: store, DBs: store, Runner: orch, Codebases: cbs, Lock: store,
		BaseDomain: cfg.BaseDomain, Storage: files,
	}
	routes := &routing.Service{
		Codebases: cbs, Sites: sites,
		Publisher: traefik.File{Path: filepath.Join(cfg.DataDir, "traefik", "dynamic", "colony.yml")},
	}
	cbs.Sites, cbs.Routes = sites, routes
	backupStore, err := backupStorage(cfg, files)
	if err != nil {
		return app{}, err
	}
	backups := &backup.Service{
		Sites: sites, Routes: routes, Dumps: dbdump.New(cfg.DB, orch), Crypt: crypt, Lock: store,
		Storage: backupStore, DB: cfg.DB,
	}
	sites.Routes, sites.Backups = routes, backups
	secrets := &secret.Service{Store: orch, Codebases: cbs, Sites: sites, Lock: store}
	sites.Secrets = secrets
	return app{
		codebases: cbs,
		sites:     sites,
		deploys:   &deploy.Service{Codebases: cbs, Images: orch, Sites: sites, Lock: store},
		backups:   backups,
		routes:    routes,
		secrets:   secrets,
	}, nil
}

// archives is a store of backup archives off the host: s3store or azstore.
type archives interface {
	NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error)
	OpenArchive(ref string) (io.ReadCloser, error)
}

// remoteArchives keeps archives in a bucket or container; scratch areas and
// site trees stay on the host. A local path is still accepted for a restore
// (a downloaded archive).
type remoteArchives struct {
	localfs.Storage
	remote archives
	scheme string // the references' prefix: s3:// or azblob://
}

func (s remoteArchives) NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error) {
	return s.remote.NewArchive(site, stamp, ext)
}

func (s remoteArchives) OpenArchive(ref string) (io.ReadCloser, error) {
	if strings.HasPrefix(ref, s.scheme) {
		return s.remote.OpenArchive(ref)
	}
	return s.Storage.OpenArchive(ref)
}

// backupStorage is the host disk, or a bucket (backup_s3) or container
// (backup_azure) for the archives.
func backupStorage(cfg kernel.Config, files localfs.Storage) (backup.Storage, error) {
	s3, az := cfg.BackupS3 != (kernel.BackupS3{}), cfg.BackupAzure != (kernel.BackupAzure{})
	switch {
	case s3 && az:
		return nil, errors.New(cfgPath + ": set backup_s3 or backup_azure, not both")
	case s3:
		remote, err := s3store.New(cfg.BackupS3, credsPath("s3_credentials"))
		return remoteArchives{Storage: files, remote: remote, scheme: "s3://"}, err
	case az:
		remote, err := azstore.New(cfg.BackupAzure, credsPath("azure_key"))
		return remoteArchives{Storage: files, remote: remote, scheme: "azblob://"}, err
	}
	return files, nil
}

// credsPath is a root-only credentials file next to the config, like db_root:
// s3_credentials (AWS credentials format), azure_key (the account key alone).
func credsPath(name string) string { return filepath.Join(filepath.Dir(cfgPath), name) }

// rootPWPath is the database root password file, next to the config. It
// is root-only (0400): a leaked config or a non-root account gives no
// database access.
func rootPWPath() string { return filepath.Join(filepath.Dir(cfgPath), "db_root") }

func readRootPW() (string, error) {
	b, err := os.ReadFile(rootPWPath())
	if errors.Is(err, fs.ErrPermission) {
		return "", errors.New("colony must run as root: " + rootPWPath() + " is readable by root only")
	}
	return strings.TrimSpace(string(b)), err
}

// openStore opens the registry as the admin: over the stack database's unix
// socket in <DataDir>/dbsock, or over TCP (and TLS) to a managed one.
func openStore(cfg kernel.Config) (*sqldb.Store, error) {
	db := cfg.Database()
	tok, err := dbPassword(db)
	if err != nil {
		return nil, err
	}
	if tok != nil {
		dsn, err := sqldb.TCPDSN(db, "")
		if err != nil {
			return nil, err
		}
		return sqldb.OpenWithPassword(cfg.DB, dsn, tok)
	}
	pw, err := readRootPW()
	if err != nil {
		return nil, err
	}
	dsn := sqldb.SocketDSN(cfg.DB, filepath.Join(cfg.DataDir, "dbsock"), pw)
	if db.External() {
		if dsn, err = sqldb.TCPDSN(db, pw); err != nil {
			return nil, err
		}
	}
	return sqldb.Open(cfg.DB, dsn)
}

func newOrchestrator(cfg kernel.Config) (hostOrchestrator, error) {
	tok, err := dbPassword(cfg.Database())
	if err != nil {
		return nil, err
	}
	o, err := swarm.New(cfg.DataDir, cfg.Database(), tok)
	if err != nil {
		return nil, err
	}
	o.TrustedProxies = cfg.TrustedProxies
	return o, nil
}

// newKubernetes is the orchestrator of a colony on Kubernetes (cfg.Kubernetes).
func newKubernetes(cfg kernel.Config) (orchestrator, error) {
	tok, err := dbPassword(cfg.Database())
	if err != nil {
		return nil, err
	}
	o, err := k8s.New(cfg.Kubernetes, cfg.Database(), tok)
	if err != nil {
		return nil, err
	}
	o.TrustedProxies = cfg.TrustedProxies
	return o, nil
}

// appOrchestrator is the orchestrator cfg runs on: Kubernetes or Swarm.
func appOrchestrator(cfg kernel.Config) (orchestrator, error) {
	if cfg.Kubernetes != (kernel.Kubernetes{}) {
		return newKube(cfg)
	}
	return newOrch(cfg)
}

// dbPassword makes the admin's sign-in token for each connection and DB job
// (db_external.auth); nil means the password in db_root.
func dbPassword(db kernel.Database) (func(context.Context) (string, error), error) {
	if db.Auth != kernel.DBAuthAWSIAM {
		return nil, nil
	}
	return rdsauth.Password(db)
}

// loadApp loads the config, migrates the registry (idempotent, so a new
// binary brings its schema along) and wires the registry and the
// orchestrator (Swarm, or Kubernetes).
func loadApp() (app, func(), error) {
	cfg, err := kernel.LoadConfig(cfgPath)
	if err != nil {
		return app{}, nil, errors.New(err.Error() + " (run colony init first?)")
	}
	store, err := openStoreFn(cfg)
	if err != nil {
		return app{}, nil, err
	}
	if err := store.Migrate(context.Background()); err != nil {
		store.Close()
		return app{}, nil, errs.Wrap("registry migration", err)
	}
	orch, err := appOrchestrator(cfg)
	if err != nil {
		store.Close()
		return app{}, nil, err
	}
	a, err := wire(cfg, store, orch)
	if err != nil {
		store.Close()
		return app{}, nil, err
	}
	return a, func() { store.Close() }, nil
}
