// Package deploy rolls a codebase to a new image and updates its sites
// (drush deploy, wp core update-db).
package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type Service struct {
	Codebases Codebases
	Images    Images
	Sites     Sites
	Lock      kernel.Locker
}

type Opts struct {
	Image       string
	Batch       int // <= 0 means 4
	Maintenance bool
	SkipConfig  bool // Drupal: updatedb + cache:rebuild instead of drush deploy (no config import)
}

type Result struct{ Deployed, Failed []string }

// Deploy rolls codebase to o.Image, records the image, moves cron to it, then
// runs the runtime's update steps (kernel.Runtime.Update) on every active
// site, o.Batch at a time. A failing site does not stop the
// others. Each site's output is buffered and written to out after its batch,
// in name order, under "==> <site>".
func (s *Service) Deploy(ctx context.Context, codebase string, o Opts, out io.Writer) (Result, error) {
	var res Result
	if o.Batch <= 0 {
		o.Batch = 4
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return res, err
	}
	defer unlock()
	rt, err := s.Codebases.Runtime(ctx, codebase)
	if err != nil {
		return res, err
	}
	if o.Maintenance && rt.Maintenance(true) == nil {
		return res, errors.New("--maintenance: colony cannot switch " + rt.Name + " to maintenance mode")
	}
	if err := s.Images.UpdateImage(ctx, codebase, o.Image); err != nil {
		return res, err
	}
	// The web service runs the new image: record it before anything else can fail.
	if err := s.Codebases.SetImage(ctx, codebase, o.Image); err != nil {
		return res, err
	}
	if err := s.Images.UpdateCronImage(ctx, codebase, o.Image); err != nil {
		return res, errs.Wrap("cron", err)
	}
	sites, err := s.Sites.Active(ctx, codebase)
	if err != nil {
		return res, err
	}
	for i := 0; i < len(sites); i += o.Batch {
		if err := ctx.Err(); err != nil {
			// Cancelled: start no new batch; the sites not started have failed.
			for _, name := range sites[i:] {
				io.WriteString(out, "==> "+name+"\nFAILED: "+err.Error()+"\n")
				res.Failed = append(res.Failed, name)
			}
			break
		}
		batch := sites[i:min(i+o.Batch, len(sites))]
		bufs := make([]bytes.Buffer, len(batch))
		fails := make([]error, len(batch))
		var wg sync.WaitGroup
		for j, name := range batch {
			wg.Go(func() { fails[j] = s.deploySite(ctx, rt, name, o, &bufs[j]) })
		}
		wg.Wait()
		for j, name := range batch {
			io.WriteString(out, "==> "+name+"\n")
			out.Write(bufs[j].Bytes())
			if fails[j] != nil {
				io.WriteString(out, "FAILED: "+fails[j].Error()+"\n")
				res.Failed = append(res.Failed, name)
			} else {
				res.Deployed = append(res.Deployed, name)
			}
		}
	}
	if len(res.Failed) > 0 {
		return res, errors.New("deploy failed on: " + strings.Join(res.Failed, ", "))
	}
	return res, nil
}

// run runs one CLI command; a non-zero exit or an error is a failure.
func (s *Service) run(ctx context.Context, rt kernel.Runtime, site string, args []string, out io.Writer) error {
	exit, err := s.Sites.Exec(ctx, site, "", args, out)
	if err == nil && exit != 0 {
		err = errors.New(rt.Tool + " " + args[0] + " exited with status " + strconv.Itoa(exit))
	}
	return err
}

func (s *Service) deploySite(ctx context.Context, rt kernel.Runtime, site string, o Opts, out io.Writer) (err error) {
	if o.Maintenance {
		// Off runs whenever on was attempted, and survives Ctrl-C.
		defer func() {
			if e := s.run(context.WithoutCancel(ctx), rt, site, rt.Maintenance(false), out); e != nil && err == nil {
				err = e
			}
		}()
		if err := s.run(ctx, rt, site, rt.Maintenance(true), out); err != nil {
			return err
		}
	}
	for _, step := range rt.Update(o.SkipConfig) {
		if err := s.run(ctx, rt, site, step, out); err != nil {
			return err
		}
	}
	return nil
}
