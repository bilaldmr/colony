// Package swarm is the Docker Swarm adapter: codebase services, secrets,
// configs and one-shot jobs, through the Docker Engine API.
package swarm

import (
	"context"
	"errors"
	"time"

	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/adapters/dockerauth"
	"github.com/bilaldmr/colony/internal/kernel"
)

const (
	netEdge       = "colony-edge"
	netDB         = "colony-db"
	labelCodebase = "colony.codebase"
	labelRuntime  = "colony.runtime" // on the web and cron services; none means drupal
)

// waitTimeout bounds every wait for a rollout or a running service.
var waitTimeout = 5 * time.Minute

// pollInterval is the delay between status polls.
var pollInterval = time.Second

// logTail is how long a finished job's log stream may take to end.
var logTail = 2 * time.Second

// Orchestrator runs codebases and jobs on Docker Swarm.
type Orchestrator struct {
	cli     *client.Client
	dataDir string
	db      kernel.Database
	// auth returns the X-Registry-Auth for an image ("" = none), sent with
	// every service create and update so private registries work and
	// short-lived tokens (ECR: 12 hours) are fresh.
	auth       func(ctx context.Context, image string) (string, error)
	dbPassword func(ctx context.Context) (string, error) // nil: the colony_db_root secret
	// TrustedProxies (CIDRs) reach the codebases as COLONY_TRUSTED_PROXIES:
	// the drop-in believes their X-Forwarded-For.
	TrustedProxies []string
}

// New connects to the Docker daemon from the environment (DOCKER_HOST etc.),
// negotiating the API version on the first request. engine is the colony's
// database engine (kernel.DBMariaDB or kernel.DBPostgres).
// dbPassword, when set, makes the admin's password for each DB job (a
// short-lived token) in place of the colony_db_root secret.
func New(dataDir string, db kernel.Database, dbPassword func(context.Context) (string, error)) (*Orchestrator, error) {
	c, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Orchestrator{cli: c, dataDir: dataDir, db: db, dbPassword: dbPassword, auth: dockerauth.Header}, nil
}

// Ref is a resolved Swarm secret or config.
type Ref struct{ ID, Name string }

// Refs are the secrets and config mounted into a codebase's services.
type Refs struct {
	RegistryRO, DB, Salt, Settings Ref
	DBCA                           Ref                           // the database's CA bundle; zero = none
	Apps                           []*swarmtypes.SecretReference // application secrets
}

// DBRefs are the secrets mounted into a database job.
type DBRefs struct{ Root, CA Ref }

// EnsureSwarm initialises a single-node Swarm if this daemon is not in one.
// create and update send a service spec with the registry credentials of its image.
func (o *Orchestrator) create(ctx context.Context, spec swarmtypes.ServiceSpec, query bool) (string, error) {
	auth, err := o.auth(ctx, spec.TaskTemplate.ContainerSpec.Image)
	if err != nil {
		return "", err
	}
	res, err := o.cli.ServiceCreate(ctx, client.ServiceCreateOptions{Spec: spec, QueryRegistry: query, EncodedRegistryAuth: auth})
	return res.ID, err
}

func (o *Orchestrator) update(ctx context.Context, svc swarmtypes.Service, spec swarmtypes.ServiceSpec, query bool) error {
	auth, err := o.auth(ctx, spec.TaskTemplate.ContainerSpec.Image)
	if err != nil {
		return err
	}
	_, err = o.cli.ServiceUpdate(ctx, svc.ID, client.ServiceUpdateOptions{Version: svc.Version, Spec: spec, QueryRegistry: query, EncodedRegistryAuth: auth})
	return err
}

func (o *Orchestrator) EnsureSwarm(ctx context.Context) error {
	info, err := o.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return err
	}
	switch st := info.Info.Swarm.LocalNodeState; st {
	case swarmtypes.LocalNodeStateActive:
		if !info.Info.Swarm.ControlAvailable {
			return errors.New("this node is a Swarm worker: run colony on a manager")
		}
		return nil
	case swarmtypes.LocalNodeStateInactive:
		_, err = o.cli.SwarmInit(ctx, client.SwarmInitOptions{ListenAddr: "0.0.0.0:2377"})
		return err
	default:
		return errors.New("swarm state is " + string(st))
	}
}

// EnsureNetwork creates an attachable overlay network if missing.
func (o *Orchestrator) EnsureNetwork(ctx context.Context, name string) error {
	res, err := o.cli.NetworkList(ctx, client.NetworkListOptions{Filters: client.Filters{}.Add("name", name)})
	if err != nil {
		return err
	}
	for _, n := range res.Items {
		if n.Name == name { // the name filter also matches substrings
			if n.Driver != "overlay" || !n.Attachable {
				return errors.New("network " + name + " exists but is not an attachable overlay")
			}
			return nil
		}
	}
	_, err = o.cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{Driver: "overlay", Attachable: true})
	return err
}
