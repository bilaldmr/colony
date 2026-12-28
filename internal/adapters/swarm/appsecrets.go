package swarm

import (
	"context"
	"sort"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/secret"
)

// Application secrets are Swarm secrets named colony_app_<random>; what they
// are is in their labels, so listing them is the inventory and needs no table.
const (
	appPrefix   = "colony_app_"
	labelKind   = "colony.kind"
	labelSite   = "colony.site"
	labelSecret = "colony.secret"
	kindApp     = "app"
)

// appTarget is the file name under /run/secrets read by colony_app_secret()
// in the drop-in: colony_app.<site>.<NAME>, or colony_app._.<NAME> codebase-wide.
func appTarget(site, name string) string {
	if site == "" {
		site = "_"
	}
	return "colony_app." + site + "." + name
}

func (o *Orchestrator) CreateAppSecret(ctx context.Context, s secret.Secret, value []byte) error {
	_, err := o.cli.SecretCreate(ctx, client.SecretCreateOptions{Spec: swarmtypes.SecretSpec{
		Annotations: swarmtypes.Annotations{Name: appPrefix + kernel.RandomHex(10), Labels: map[string]string{
			labelKind: kindApp, labelCodebase: s.Codebase, labelSite: s.Site, labelSecret: s.Name,
		}},
		Data: value,
	}})
	return err
}

// listApp returns the application secrets of codebase ("" = all).
func (o *Orchestrator) listApp(ctx context.Context, codebase string) ([]swarmtypes.Secret, error) {
	f := client.Filters{}.Add("label", labelKind+"="+kindApp)
	if codebase != "" {
		f = f.Add("label", labelCodebase+"="+codebase)
	}
	res, err := o.cli.SecretList(ctx, client.SecretListOptions{Filters: f})
	return res.Items, err
}

func toSecret(x swarmtypes.Secret) secret.Secret {
	l := x.Spec.Labels
	return secret.Secret{ID: x.ID, Codebase: l[labelCodebase], Site: l[labelSite], Name: l[labelSecret], CreatedAt: x.CreatedAt}
}

func (o *Orchestrator) ListAppSecrets(ctx context.Context, codebase string) ([]secret.Secret, error) {
	items, err := o.listApp(ctx, codebase)
	if err != nil {
		return nil, err
	}
	out := make([]secret.Secret, len(items))
	for i, x := range items {
		out[i] = toSecret(x)
	}
	return out, nil
}

func (o *Orchestrator) RemoveAppSecret(ctx context.Context, id string) error {
	_, err := o.cli.SecretRemove(ctx, id, client.SecretRemoveOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// appRefs are the mounts of the newest version of each application secret
// of codebase, leaving out the ids in skip.
func (o *Orchestrator) appRefs(ctx context.Context, codebase string, skip ...string) ([]*swarmtypes.SecretReference, error) {
	items, err := o.listApp(ctx, codebase)
	if err != nil {
		return nil, err
	}
	skipped := map[string]bool{}
	for _, id := range skip {
		skipped[id] = true
	}
	newest := map[string]swarmtypes.Secret{}
	for _, x := range items {
		l := x.Spec.Labels
		t := appTarget(l[labelSite], l[labelSecret])
		if cur, ok := newest[t]; !skipped[x.ID] && (!ok || x.CreatedAt.After(cur.CreatedAt)) {
			newest[t] = x
		}
	}
	refs := make([]*swarmtypes.SecretReference, 0, len(newest))
	for t, x := range newest {
		refs = append(refs, &swarmtypes.SecretReference{
			SecretID: x.ID, SecretName: x.Spec.Name,
			File: &swarmtypes.SecretReferenceFileTarget{Name: t, UID: "33", GID: "33", Mode: 0o400},
		})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].File.Name < refs[j].File.Name })
	return refs, nil
}

// withAppRefs replaces the application secret mounts in refs with app.
func withAppRefs(refs, app []*swarmtypes.SecretReference) []*swarmtypes.SecretReference {
	out := make([]*swarmtypes.SecretReference, 0, len(refs)+len(app))
	for _, r := range refs {
		if !strings.HasPrefix(r.SecretName, appPrefix) {
			out = append(out, r)
		}
	}
	return append(out, app...)
}

// SyncAppSecrets updates the secret mounts of both services of codebase in
// place (image, cron interval and the rest stay) and waits for the web rollout.
func (o *Orchestrator) SyncAppSecrets(ctx context.Context, codebase string, skip ...string) error {
	app, err := o.appRefs(ctx, codebase, skip...)
	if err != nil {
		return err
	}
	for _, name := range []string{webName(codebase), cronName(codebase)} {
		svc, err := o.inspect(ctx, name)
		if err != nil {
			return err
		}
		spec := svc.Spec
		cs := *spec.TaskTemplate.ContainerSpec
		cs.Secrets = withAppRefs(cs.Secrets, app)
		spec.TaskTemplate.ContainerSpec = &cs
		spec.TaskTemplate.ForceUpdate++
		if err := o.update(ctx, svc, spec, false); err != nil {
			return err
		}
	}
	return o.waitRollout(ctx, webName(codebase))
}

// removeAppSecrets removes every application secret of a removed codebase.
func (o *Orchestrator) removeAppSecrets(ctx context.Context, codebase string) error {
	items, err := o.listApp(ctx, codebase)
	if err != nil {
		return err
	}
	for _, x := range items {
		if err := o.RemoveAppSecret(ctx, x.ID); err != nil {
			return err
		}
	}
	return nil
}
