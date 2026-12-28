package site

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Runtime is the runtime of codebase; a missing codebase says so.
func (s *Service) Runtime(ctx context.Context, codebase string) (kernel.Runtime, error) {
	rt, err := s.Codebases.Runtime(ctx, codebase)
	if errors.Is(err, errs.ErrNotFound) {
		return rt, errors.New("codebase " + codebase + " does not exist")
	}
	return rt, err
}

// Exec runs the site's CLI (drush, wp, colony-app) with args against an
// active or installing site, as https://<primary host>. cli, if set, must be
// the runtime's colony command (kernel.Runtime.CLI). It takes no lock.
func (s *Service) Exec(ctx context.Context, site, cli string, args []string, out io.Writer) (int, error) {
	st, err := s.Repo.GetSite(ctx, site)
	if err != nil {
		return 0, errs.Wrap("site "+site, err)
	}
	if st.Status != kernel.StatusActive && st.Status != kernel.StatusInstalling {
		return 0, errors.New("site " + site + " is " + st.Status)
	}
	rt, err := s.Runtime(ctx, st.Codebase)
	if err != nil {
		return 0, err
	}
	if cli != "" && cli != rt.CLI {
		return 0, errors.New("site " + site + " runs " + rt.Name + ": use colony " + rt.CLI)
	}
	doms, err := s.Repo.ListDomains(ctx, site)
	if err != nil {
		return 0, err
	}
	for _, d := range doms {
		if d.Primary {
			return s.Runner.Run(ctx, st.Codebase, rt.Command("https://"+d.Host, args), out)
		}
	}
	return 0, errors.New("site " + site + " has no primary domain")
}

// ClearCache empties a site's caches; a failure carries the CLI's output.
func (s *Service) ClearCache(ctx context.Context, site string) error {
	cb, err := s.CodebaseOf(ctx, site)
	if err != nil {
		return err
	}
	rt, err := s.Runtime(ctx, cb)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	exit, err := s.Exec(ctx, site, "", rt.CacheClear(), &out)
	if err == nil && exit != 0 {
		err = errors.New(rt.Tool + " " + strings.Join(rt.CacheClear(), " ") + " exited with status " + strconv.Itoa(exit) + ": " + strings.TrimSpace(out.String()))
	}
	return err
}
