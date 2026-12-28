package site

import (
	"context"
	"io"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Site is one site with its own database and files.
type Site struct {
	Name, Codebase, Status string
	CreatedAt              time.Time
}

// Domain is a host that serves a site.
type Domain struct {
	Host, Site string
	Primary    bool
}

// ErrDomainTaken is returned when a host already belongs to a site.
type ErrDomainTaken struct{ Host, Site string }

func (e ErrDomainTaken) Error() string {
	return "domain " + e.Host + " already belongs to site " + e.Site
}

// Repo stores sites and domains. Satisfied by adapters/sqldb.
type Repo interface {
	AddSite(ctx context.Context, s Site) error                      // errs.ErrExists if taken
	GetSite(ctx context.Context, name string) (Site, error)         // errs.ErrNotFound if missing
	ListSites(ctx context.Context, codebase string) ([]Site, error) // "" = all, name order
	SetSiteStatus(ctx context.Context, name, status string) error
	DeleteSite(ctx context.Context, name string) error
	AddDomain(ctx context.Context, d Domain) error // ErrDomainTaken if owned
	RemoveDomain(ctx context.Context, host string) error
	MoveDomain(ctx context.Context, host, site string) error        // kernel.ErrNotFound if unknown
	ListDomains(ctx context.Context, site string) ([]Domain, error) // "" = all, host order
}

// Storage holds a site's files and private trees. Satisfied by adapters/localfs.
type Storage interface {
	EnsureSite(codebase, site string) error // idempotent
	RemoveSite(codebase, site string) error
}

// Databases manages site databases. Satisfied by adapters/sqldb.
type Databases interface {
	CreateSiteDatabase(ctx context.Context, db, user string) error // idempotent
	DropSiteDatabase(ctx context.Context, db, user string) error   // revokes user's grant, then drops
}

// Runner runs a codebase's CLI. Satisfied by adapters/swarm.
type Runner interface {
	// cmd (kernel.Runtime.Command) as a one-shot job with the web service's
	// container contract, as kernel.WebUser.
	Run(ctx context.Context, codebase string, cmd []string, out io.Writer) (exit int, err error)
}

// Codebases looks codebases up. Satisfied by codebase.Service.
type Codebases interface {
	Runtime(ctx context.Context, name string) (kernel.Runtime, error) // errs.ErrNotFound if missing
}

// Routes publishes the routes of the registry. Satisfied by routing.Service.
type Routes interface {
	Sync(ctx context.Context) error
}

// Backuper archives a site. Satisfied by backup.Service.
type Backuper interface {
	Backup(ctx context.Context, site string) (path string, err error)
}

// Secrets removes a site's application secrets. Satisfied by secret.Service.
type Secrets interface {
	RemoveSite(ctx context.Context, codebase, site string) error // caller holds the lock
}
