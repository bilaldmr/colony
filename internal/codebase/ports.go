package codebase

import (
	"context"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Codebase is one application image serving a group of sites.
type Codebase struct {
	Name, Image string
	Port        int
	Docroot     string
	Runtime     string // kernel.RuntimeDrupal, RuntimeWordPress
	CreatedAt   time.Time
}

// Spec describes the services of one codebase.
type Spec struct {
	Name, Image, Docroot string
	Port                 int
	CronInterval         time.Duration // default 15m
	Runtime              kernel.Runtime
}

// Repo stores codebases. Satisfied by adapters/sqldb.
type Repo interface {
	AddCodebase(ctx context.Context, c Codebase) error // errs.ErrExists if taken
	UpdateCodebase(ctx context.Context, c Codebase) error
	GetCodebase(ctx context.Context, name string) (Codebase, error) // errs.ErrNotFound if missing
	ListCodebases(ctx context.Context) ([]Codebase, error)
	DeleteCodebase(ctx context.Context, name string) error
}

// Users manages database users. Satisfied by adapters/sqldb.
type Users interface {
	EnsureUser(ctx context.Context, user, password string) error
}

// Orchestrator runs a codebase's containers on kernel's container contract.
// Satisfied by adapters/swarm.
type Orchestrator interface {
	EnsureSecret(ctx context.Context, name string, value []byte) (created bool, err error)
	RemoveSecret(ctx context.Context, name string) error
	// Creates or updates the codebase's web service and its cron; waits until
	// the web service is healthy (kernel.HealthPath).
	UpsertCodebase(ctx context.Context, s Spec) error
	RemoveCodebase(ctx context.Context, name string) error
}

// Storage holds a codebase's file trees, which its services mount.
// Satisfied by adapters/localfs.
type Storage interface {
	EnsureCodebase(name string) error // idempotent; before the services start
	RemoveCodebase(name string) error // keeps anything left in it
}

// Sites counts the sites of a codebase. Satisfied by site.Service.
type Sites interface {
	Count(ctx context.Context, codebase string) (int, error)
}

// Routes publishes the routes of the registry. Satisfied by routing.Service.
type Routes interface {
	Sync(ctx context.Context) error
}
