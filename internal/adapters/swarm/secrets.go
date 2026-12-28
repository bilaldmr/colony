package swarm

import (
	"context"
	"errors"
	"os"

	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/runtimes/drupal"
	"github.com/bilaldmr/colony/runtimes/wordpress"
)

func (o *Orchestrator) findSecret(ctx context.Context, name string) (Ref, bool, error) {
	res, err := o.cli.SecretList(ctx, client.SecretListOptions{Filters: client.Filters{}.Add("name", name)})
	if err != nil {
		return Ref{}, false, err
	}
	for _, s := range res.Items {
		if s.Spec.Name == name { // the name filter also matches prefixes
			return Ref{ID: s.ID, Name: name}, true, nil
		}
	}
	return Ref{}, false, nil
}

func (o *Orchestrator) secret(ctx context.Context, name string) (Ref, error) {
	r, ok, err := o.findSecret(ctx, name)
	if err == nil && !ok {
		err = errors.New("secret " + name + " does not exist")
	}
	return r, err
}

// EnsureSecret creates the secret if missing. Secrets are immutable: an
// existing one keeps its value.
func (o *Orchestrator) EnsureSecret(ctx context.Context, name string, value []byte) (bool, error) {
	_, ok, err := o.findSecret(ctx, name)
	if err != nil || ok {
		return false, err
	}
	_, err = o.cli.SecretCreate(ctx, client.SecretCreateOptions{Spec: swarmtypes.SecretSpec{
		Annotations: swarmtypes.Annotations{Name: name}, Data: value,
	}})
	return err == nil, err
}

// RemoveSecret removes the secret; a missing secret is not an error.
func (o *Orchestrator) RemoveSecret(ctx context.Context, name string) error {
	r, ok, err := o.findSecret(ctx, name)
	if err != nil || !ok {
		return err
	}
	_, err = o.cli.SecretRemove(ctx, r.ID, client.SecretRemoveOptions{})
	return err
}

// dropIns are the drop-ins by runtime.
var dropIns = map[string][]byte{kernel.RuntimeDrupal: drupal.SettingsPHP, kernel.RuntimeWordPress: wordpress.ConfigPHP}

// settingsConfig returns the config of rt's current drop-in, creating it if
// missing; zero for a runtime without one.
func (o *Orchestrator) settingsConfig(ctx context.Context, rt kernel.Runtime) (Ref, error) {
	b, ok := dropIns[rt.Name]
	if !ok {
		return Ref{}, nil
	}
	return o.config(ctx, settingsConfigName(b), b)
}

// caConfig returns the config of the database's CA bundle, read from the
// host; zero when there is none.
func (o *Orchestrator) caConfig(ctx context.Context) (Ref, error) {
	if o.db.CAFile == "" {
		return Ref{}, nil
	}
	b, err := os.ReadFile(o.db.CAFile)
	if err != nil {
		return Ref{}, err
	}
	return o.config(ctx, configName("colony_db_ca_", b), b)
}

// config returns the config name, creating it with data if missing.
func (o *Orchestrator) config(ctx context.Context, name string, data []byte) (Ref, error) {
	res, err := o.cli.ConfigList(ctx, client.ConfigListOptions{Filters: client.Filters{}.Add("name", name)})
	if err != nil {
		return Ref{}, err
	}
	for _, c := range res.Items {
		if c.Spec.Name == name {
			return Ref{ID: c.ID, Name: name}, nil
		}
	}
	cr, err := o.cli.ConfigCreate(ctx, client.ConfigCreateOptions{Spec: swarmtypes.ConfigSpec{
		Annotations: swarmtypes.Annotations{Name: name}, Data: data,
	}})
	return Ref{ID: cr.ID, Name: name}, err
}

// SecretExists reports whether a Swarm secret exists.
func (o *Orchestrator) SecretExists(ctx context.Context, name string) (bool, error) {
	_, ok, err := o.findSecret(ctx, name)
	return ok, err
}
