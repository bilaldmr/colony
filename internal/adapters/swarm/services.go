package swarm

import (
	"context"
	"errors"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// rolloutState reports whether an update is finished; an error if it did not
// complete. Only completed is success: nil (not started yet), updating,
// rollback_started and unknown states mean "keep waiting".
func rolloutState(st *swarmtypes.UpdateStatus) (bool, error) {
	if st == nil {
		return false, nil
	}
	switch st.State {
	case swarmtypes.UpdateStateCompleted:
		return true, nil
	case swarmtypes.UpdateStateRollbackCompleted:
		return true, errors.New("the new tasks did not become healthy; rolled back to the previous version, which keeps serving (" + st.Message + "); see docker service ps --no-trunc")
	case swarmtypes.UpdateStateRollbackPaused, swarmtypes.UpdateStatePaused:
		return true, errors.New("update " + string(st.State) + ": " + st.Message + "; see docker service ps --no-trunc")
	}
	return false, nil
}

// poll calls f every pollInterval until it reports done, an error, or waitTimeout.
func poll(ctx context.Context, what string, f func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	for {
		done, err := f()
		if done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return errs.Wrap("waiting for "+what, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func (o *Orchestrator) inspect(ctx context.Context, name string) (swarmtypes.Service, error) {
	res, err := o.cli.ServiceInspect(ctx, name, client.ServiceInspectOptions{})
	return res.Service, err
}

// upsert creates the service or replaces the spec of an existing one;
// updated reports the latter. An update always bumps ForceUpdate so it starts
// a rollout that waitRollout can follow.
func (o *Orchestrator) upsert(ctx context.Context, spec swarmtypes.ServiceSpec) (updated bool, err error) {
	cur, err := o.inspect(ctx, spec.Name)
	if cerrdefs.IsNotFound(err) {
		_, err = o.create(ctx, spec, true)
		return false, err
	}
	if err != nil {
		return false, err
	}
	spec.TaskTemplate.ForceUpdate = cur.Spec.TaskTemplate.ForceUpdate + 1
	return true, o.update(ctx, cur, spec, true)
}

// waitRollout waits until the update of service name completes. It relies on
// swarmkit resetting UpdateStatus to nil in the same store write as a
// (non-rollback) spec update, so a stale state from an earlier update is
// never read after ServiceUpdate returns.
func (o *Orchestrator) waitRollout(ctx context.Context, name string) error {
	err := poll(ctx, name+" rollout", func() (bool, error) {
		svc, err := o.inspect(ctx, name)
		if err != nil {
			return false, err
		}
		return rolloutState(svc.UpdateStatus)
	})
	if err != nil {
		return errs.Wrap(name, err)
	}
	return nil
}

// UpsertCodebase creates or updates colony-cb-<name> and colony-cron-<name>
// and waits until the web service runs its desired replicas.
func (o *Orchestrator) UpsertCodebase(ctx context.Context, s codebase.Spec) error {
	var refs Refs
	var err error
	for _, x := range []struct {
		r    *Ref
		name string
	}{{&refs.RegistryRO, kernel.RegistryROSecret}, {&refs.DB, kernel.CodebaseDBSecret(s.Name)}, {&refs.Salt, kernel.CodebaseSaltSecret(s.Name)}} {
		if *x.r, err = o.secret(ctx, x.name); err != nil {
			return err
		}
	}
	if refs.Settings, err = o.settingsConfig(ctx, withDefaults(s).Runtime); err != nil {
		return err
	}
	if refs.DBCA, err = o.caConfig(ctx); err != nil {
		return err
	}
	if refs.Apps, err = o.appRefs(ctx, s.Name); err != nil {
		return err
	}
	updated, err := o.upsert(ctx, codebaseServiceSpec(s, refs, o.db, o.TrustedProxies, o.dataDir))
	if err != nil {
		return err
	}
	if _, err := o.upsert(ctx, cronServiceSpec(s, refs, o.db, o.TrustedProxies, o.dataDir)); err != nil {
		return err
	}
	name := webName(s.Name)
	if updated {
		return o.waitRollout(ctx, name)
	}
	return poll(ctx, name+" to run", func() (bool, error) {
		res, err := o.cli.ServiceList(ctx, client.ServiceListOptions{Status: true, Filters: client.Filters{}.Add("name", name)})
		if err != nil {
			return false, err
		}
		for _, svc := range res.Items {
			if svc.Spec.Name == name && svc.ServiceStatus != nil {
				st := svc.ServiceStatus
				return st.DesiredTasks > 0 && st.RunningTasks >= st.DesiredTasks, nil
			}
		}
		return false, nil
	})
}

// UpdateImage rolls colony-cb-<codebase> to image and waits for the rollout.
// ForceUpdate makes every call a real rollout, so a re-pushed tag is pulled again.
func (o *Orchestrator) UpdateImage(ctx context.Context, codebase, image string) error {
	name := webName(codebase)
	if err := o.setImage(ctx, name, image); err != nil {
		return err
	}
	return o.waitRollout(ctx, name)
}

// UpdateCronImage points colony-cron-<codebase> at image; it does not wait.
func (o *Orchestrator) UpdateCronImage(ctx context.Context, codebase, image string) error {
	return o.setImage(ctx, cronName(codebase), image)
}

// setImage sets the image of service name and points it at the current
// drop-in config (created if missing), so the drop-in follows the CLI version.
// Older configs are left in place.
func (o *Orchestrator) setImage(ctx context.Context, name, image string) error {
	svc, err := o.inspect(ctx, name)
	if err != nil {
		return err
	}
	rt := runtimeOf(svc.Spec.Labels)
	settings, err := o.settingsConfig(ctx, rt)
	if err != nil {
		return err
	}
	ca, err := o.caConfig(ctx)
	if err != nil {
		return err
	}
	spec := svc.Spec
	cs := *spec.TaskTemplate.ContainerSpec
	cs.Image = image
	cfgs := configs(rt, settings, ca)
	for _, c := range cs.Configs {
		if c.File == nil || (rt.DropIn == "" || c.File.Name != rt.DropIn) && c.File.Name != kernel.CATarget {
			cfgs = append(cfgs, c)
		}
	}
	cs.Configs = cfgs
	spec.TaskTemplate.ContainerSpec = &cs
	spec.TaskTemplate.ForceUpdate++
	return o.update(ctx, svc, spec, true)
}

// RemoveCodebase removes both services of a codebase; missing ones are skipped.
func (o *Orchestrator) RemoveCodebase(ctx context.Context, name string) error {
	for _, n := range []string{cronName(name), webName(name)} {
		if _, err := o.cli.ServiceRemove(ctx, n, client.ServiceRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	return o.removeAppSecrets(ctx, name)
}
