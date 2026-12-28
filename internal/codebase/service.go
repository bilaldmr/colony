// Package codebase manages codebases: their secrets, DB user, registry row and services.
package codebase

import (
	"context"
	"errors"
	"path"
	"regexp"
	"strconv"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// docrootRE is an absolute path the cron loop can put in a shell command.
var docrootRE = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)

type Service struct {
	Repo    Repo
	Users   Users
	Orch    Orchestrator
	Sites   Sites
	Routes  Routes
	Lock    kernel.Locker
	Storage Storage
	Engine  string // the colony's database engine (kernel.DBMariaDB, DBPostgres)
}

func secrets(name string) (db, salt string) {
	return kernel.CodebaseDBSecret(name), kernel.CodebaseSaltSecret(name)
}

// Add creates or updates a codebase: secrets, DB user, registry row and
// services. Re-running updates image, port and docroot; existing secrets
// (and so the DB password) are kept, and so is the runtime, which "" means
// (kernel.RuntimeDrupal for a new codebase). Port 0 and docroot "" mean the
// defaults; an optional cron interval (default 15m) is passed to the
// orchestrator.
func (s *Service) Add(ctx context.Context, name, runtime, image string, port int, docroot string, cron ...time.Duration) (err error) {
	if err := kernel.ValidateName(name); err != nil {
		return err
	}
	if image == "" {
		return errors.New("an image is required")
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	rt, err := s.runtimeFor(ctx, name, runtime)
	if err != nil {
		return err
	}
	if port == 0 {
		port = rt.Port
	}
	if port < 1 || port > 65535 {
		return errors.New("invalid port " + strconv.Itoa(port) + ": 1-65535")
	}
	if docroot == "" {
		docroot = rt.Docroot
	}
	if !docrootRE.MatchString(docroot) || path.Clean(docroot) != docroot {
		return errors.New("invalid docroot " + strconv.Quote(docroot) + ": an absolute path of letters, digits, . _ -")
	}

	// A secret created here but not followed through would hold a password
	// that is never set on the user and cannot be read back: remove it.
	var created []string
	defer func() {
		if err != nil {
			for _, sec := range created {
				_ = s.Orch.RemoveSecret(context.WithoutCancel(ctx), sec)
			}
		}
	}()
	dbSecret, saltSecret := secrets(name)
	pw := kernel.RandomHex(32)
	ok, err := s.Orch.EnsureSecret(ctx, dbSecret, []byte(pw))
	if err != nil {
		return err
	}
	if ok {
		created = append(created, dbSecret)
		if err = s.Users.EnsureUser(ctx, kernel.CodebaseUser(name), pw); err != nil {
			return err
		}
	}
	if ok, err = s.Orch.EnsureSecret(ctx, saltSecret, []byte(kernel.RandomHex(32))); err != nil {
		return err
	}
	if ok {
		created = append(created, saltSecret)
	}

	row := Codebase{Name: name, Image: image, Port: port, Docroot: docroot, Runtime: rt.Name}
	if err = s.Repo.AddCodebase(ctx, row); errors.Is(err, errs.ErrExists) {
		err = s.Repo.UpdateCodebase(ctx, row)
	}
	if err != nil {
		return err
	}
	if err = s.Storage.EnsureCodebase(name); err != nil { // must exist before the services mount it
		return err
	}
	spec := Spec{Name: name, Image: image, Port: port, Docroot: docroot, Runtime: rt}
	if len(cron) > 0 {
		spec.CronInterval = cron[0]
	}
	if err = s.Orch.UpsertCodebase(ctx, spec); err != nil {
		return err
	}
	return s.Routes.Sync(ctx) // the port is part of every route's server URL
}

// runtimeFor is the runtime of codebase name: an existing codebase keeps its
// own; want, if set, must match it.
func (s *Service) runtimeFor(ctx context.Context, name, want string) (kernel.Runtime, error) {
	switch cur, err := s.Repo.GetCodebase(ctx, name); {
	case err == nil:
		if want != "" && want != cur.Runtime {
			return kernel.Runtime{}, errors.New("codebase " + name + " runs " + cur.Runtime + "; the runtime of a codebase is fixed")
		}
		want = cur.Runtime
	case !errors.Is(err, errs.ErrNotFound):
		return kernel.Runtime{}, err
	}
	rt, err := kernel.RuntimeNamed(want)
	if err == nil && !rt.Supports(s.Engine) {
		err = errors.New(rt.Name + " does not run on " + s.Engine)
	}
	return rt, err
}

// Runtime returns the runtime of codebase name; errs.ErrNotFound if missing.
func (s *Service) Runtime(ctx context.Context, name string) (kernel.Runtime, error) {
	cb, err := s.Repo.GetCodebase(ctx, name)
	if err != nil {
		return kernel.Runtime{}, errs.Wrap("codebase "+name, err)
	}
	return kernel.RuntimeNamed(cb.Runtime)
}

// Remove removes the services, secrets and registry row of a codebase
// without sites. The DB user is left in place.
func (s *Service) Remove(ctx context.Context, name string) error {
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := s.Repo.GetCodebase(ctx, name); err != nil {
		return errs.Wrap("codebase "+name, err)
	}
	n, err := s.Sites.Count(ctx, name)
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New("codebase " + name + " still has " + strconv.Itoa(n) + " sites")
	}
	if err := s.Orch.RemoveCodebase(ctx, name); err != nil {
		return err
	}
	dbSecret, saltSecret := secrets(name)
	for _, sec := range []string{dbSecret, saltSecret} {
		if err := s.Orch.RemoveSecret(ctx, sec); err != nil {
			return err
		}
	}
	if err := s.Storage.RemoveCodebase(name); err != nil {
		return err
	}
	return s.Repo.DeleteCodebase(ctx, name)
}

// List returns every codebase in name order.
func (s *Service) List(ctx context.Context) ([]Codebase, error) {
	return s.Repo.ListCodebases(ctx)
}

// Exists reports whether codebase name exists.
func (s *Service) Exists(ctx context.Context, name string) (bool, error) {
	_, err := s.Repo.GetCodebase(ctx, name)
	if errors.Is(err, errs.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SetImage records a new image for an existing codebase. It takes no lock:
// the caller (deploy) holds it.
func (s *Service) SetImage(ctx context.Context, name, image string) error {
	cb, err := s.Repo.GetCodebase(ctx, name)
	if err != nil {
		return errs.Wrap("codebase "+name, err)
	}
	cb.Image = image
	return s.Repo.UpdateCodebase(ctx, cb)
}

// Ports returns the HTTP port of every codebase, by name.
func (s *Service) Ports(ctx context.Context) (map[string]int, error) {
	cbs, err := s.Repo.ListCodebases(ctx)
	if err != nil {
		return nil, err
	}
	ports := make(map[string]int, len(cbs))
	for _, cb := range cbs {
		ports[cb.Name] = cb.Port
	}
	return ports, nil
}
