// Package secret manages application secrets (third-party credentials) of
// codebases and sites, so they live neither in files, the database nor
// config exports, and every one of them is listed in one place.
package secret

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strconv"

	"github.com/bilaldmr/colony/internal/kernel"
)

var nameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

type Service struct {
	Store     Store
	Codebases Codebases
	Sites     Sites
	Lock      kernel.Locker
}

// Scope is where a secret belongs: a site, or (Site "") a whole codebase.
// The codebase is the trust boundary: every site of a codebase runs in the
// same containers, so a site secret is a label for the drop-in, not a wall.
type Scope struct{ Codebase, Site string }

// Resolve fills the codebase of a site scope and checks the scope exists.
func (s *Service) Resolve(ctx context.Context, sc Scope) (Scope, error) {
	if sc.Site != "" {
		if err := kernel.ValidateName(sc.Site); err != nil {
			return sc, err
		}
		cb, err := s.Sites.CodebaseOf(ctx, sc.Site)
		if err != nil {
			return sc, err
		}
		if sc.Codebase != "" && sc.Codebase != cb {
			return sc, errors.New("site " + sc.Site + " is in codebase " + cb + ", not " + sc.Codebase)
		}
		sc.Codebase = cb
		return sc, nil
	}
	if err := kernel.ValidateName(sc.Codebase); err != nil {
		return sc, err
	}
	ok, err := s.Codebases.Exists(ctx, sc.Codebase)
	if err == nil && !ok {
		err = errors.New("codebase " + sc.Codebase + " does not exist")
	}
	return sc, err
}

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("invalid secret name " + strconv.Quote(name) + ": must match " + nameRE.String())
	}
	return nil
}

// Set stores a new version of name in sc, rolls the codebase's services onto
// it and removes the older versions. Setting an existing name rotates it.
func (s *Service) Set(ctx context.Context, sc Scope, name string, value []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	if len(value) == 0 {
		return errors.New("empty secret value")
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if sc, err = s.Resolve(ctx, sc); err != nil {
		return err
	}
	old, err := s.versions(ctx, sc, name)
	if err != nil {
		return err
	}
	if err := s.Store.CreateAppSecret(ctx, Secret{Codebase: sc.Codebase, Site: sc.Site, Name: name}, value); err != nil {
		return err
	}
	if err := s.Store.SyncAppSecrets(ctx, sc.Codebase); err != nil {
		return err
	}
	return s.remove(ctx, old)
}

// Remove deletes every version of name in sc.
func (s *Service) Remove(ctx context.Context, sc Scope, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if sc, err = s.Resolve(ctx, sc); err != nil {
		return err
	}
	old, err := s.versions(ctx, sc, name)
	if err != nil {
		return err
	}
	if len(old) == 0 {
		return errors.New("no secret " + name + " in " + describe(sc))
	}
	return s.unmount(ctx, sc.Codebase, old)
}

// RemoveSite deletes every secret of a site being deleted. The caller holds
// the lock.
func (s *Service) RemoveSite(ctx context.Context, codebase, site string) error {
	all, err := s.Store.ListAppSecrets(ctx, codebase)
	if err != nil {
		return err
	}
	var old []Secret
	for _, x := range all {
		if x.Site == site {
			old = append(old, x)
		}
	}
	if len(old) == 0 {
		return nil
	}
	return s.unmount(ctx, codebase, old)
}

// List returns the newest version of each secret, of one codebase or ("") all,
// by codebase, site and name. Values are never returned.
func (s *Service) List(ctx context.Context, codebase string) ([]Secret, error) {
	all, err := s.Store.ListAppSecrets(ctx, codebase)
	if err != nil {
		return nil, err
	}
	newest := map[[3]string]Secret{}
	for _, x := range all {
		k := [3]string{x.Codebase, x.Site, x.Name}
		if cur, ok := newest[k]; !ok || x.CreatedAt.After(cur.CreatedAt) {
			newest[k] = x
		}
	}
	out := make([]Secret, 0, len(newest))
	for _, x := range newest {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Codebase != b.Codebase {
			return a.Codebase < b.Codebase
		}
		if a.Site != b.Site {
			return a.Site < b.Site
		}
		return a.Name < b.Name
	})
	return out, nil
}

func (s *Service) versions(ctx context.Context, sc Scope, name string) ([]Secret, error) {
	all, err := s.Store.ListAppSecrets(ctx, sc.Codebase)
	if err != nil {
		return nil, err
	}
	var vs []Secret
	for _, x := range all {
		if x.Site == sc.Site && x.Name == name {
			vs = append(vs, x)
		}
	}
	return vs, nil
}

// unmount removes versions and rolls the services off them.
func (s *Service) unmount(ctx context.Context, codebase string, vs []Secret) error {
	// Orchestrators may refuse to remove a secret in use (Swarm does): roll off them first.
	ids := make([]string, len(vs))
	for i, v := range vs {
		ids[i] = v.ID
	}
	if err := s.Store.SyncAppSecrets(ctx, codebase, ids...); err != nil {
		return err
	}
	return s.remove(ctx, vs)
}

func (s *Service) remove(ctx context.Context, vs []Secret) error {
	var errs []error
	for _, v := range vs {
		if err := s.Store.RemoveAppSecret(ctx, v.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func describe(sc Scope) string {
	if sc.Site != "" {
		return "site " + sc.Site
	}
	return "codebase " + sc.Codebase
}
