package secret

import (
	"context"
	"time"
)

// Secret is one version of an application secret (an API key, a client
// secret) of a codebase. Site "" means every site of the codebase. Values
// never leave the orchestrator: the codebase's containers read them from
// tmpfs and nothing writes them to disk.
type Secret struct {
	ID, Codebase, Site, Name string
	CreatedAt                time.Time // when this version was set
}

// Store keeps secret versions and mounts the newest of each into the
// codebase's services. Satisfied by adapters/swarm.
type Store interface {
	CreateAppSecret(ctx context.Context, s Secret, value []byte) error
	ListAppSecrets(ctx context.Context, codebase string) ([]Secret, error) // codebase "" = all
	RemoveAppSecret(ctx context.Context, id string) error
	// SyncAppSecrets mounts the newest version of each secret of codebase,
	// leaving out the ids in skip, into its services and waits for the rollout.
	SyncAppSecrets(ctx context.Context, codebase string, skip ...string) error
}

// Codebases checks codebases. Satisfied by codebase.Service.
type Codebases interface {
	Exists(ctx context.Context, name string) (bool, error)
}

// Sites finds a site's codebase. Satisfied by site.Service.
type Sites interface {
	CodebaseOf(ctx context.Context, site string) (string, error) // errs.ErrNotFound if missing
}
