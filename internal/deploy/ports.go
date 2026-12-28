package deploy

import (
	"context"
	"io"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Codebases looks up and updates codebases. Satisfied by codebase.Service.
type Codebases interface {
	Runtime(ctx context.Context, name string) (kernel.Runtime, error) // errs.ErrNotFound if missing
	SetImage(ctx context.Context, name, image string) error
}

// Images rolls a codebase's services to a new image. Satisfied by adapters/swarm.
type Images interface {
	// Rolls the codebase's web service to image (new containers before old
	// ones stop, back to the old image on failure); waits; error if rolled back.
	UpdateImage(ctx context.Context, codebase, image string) error
	// Points the codebase's cron at image.
	UpdateCronImage(ctx context.Context, codebase, image string) error
}

// Sites lists sites and runs their CLI. Satisfied by site.Service.
type Sites interface {
	Active(ctx context.Context, codebase string) ([]string, error)
	Exec(ctx context.Context, site, tool string, args []string, out io.Writer) (exit int, err error) // tool "": the site's
}
