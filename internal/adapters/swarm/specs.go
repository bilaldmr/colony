package swarm

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	swarmtypes "github.com/moby/moby/api/types/swarm"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
)

func webName(cb string) string { return "colony-cb-" + cb }

func cronName(cb string) string { return "colony-cron-" + cb }

func settingsConfigName(b []byte) string { return configName("colony_settings_", b) }

// configName names a config after its content: configs are immutable.
func configName(prefix string, b []byte) string {
	sum := sha256.Sum256(b)
	return prefix + hex.EncodeToString(sum[:])[:12]
}

// caRef mounts the CA bundle config r at kernel.CATarget, readable by all: it is public.
func caRef(r Ref) *swarmtypes.ConfigReference {
	return &swarmtypes.ConfigReference{
		ConfigID: r.ID, ConfigName: r.Name,
		File: &swarmtypes.ConfigReferenceFileTarget{Name: kernel.CATarget, UID: "0", GID: "0", Mode: 0o444},
	}
}

// configs are rt's drop-in, if it has one, and the CA bundle, if any.
func configs(rt kernel.Runtime, settings, ca Ref) []*swarmtypes.ConfigReference {
	var c []*swarmtypes.ConfigReference
	if rt.DropIn != "" {
		c = append(c, settingsRef(settings, rt.DropIn))
	}
	if ca.ID != "" {
		c = append(c, caRef(ca))
	}
	return c
}

func withDefaults(s codebase.Spec) codebase.Spec {
	if s.Runtime.Name == "" {
		s.Runtime = runtimeOf(nil)
	}
	if s.Port == 0 {
		s.Port = s.Runtime.Port
	}
	if s.Docroot == "" {
		s.Docroot = s.Runtime.Docroot
	}
	if s.CronInterval == 0 {
		s.CronInterval = 15 * time.Minute
	}
	return s
}

func secretRef(r Ref, uid string) *swarmtypes.SecretReference {
	return &swarmtypes.SecretReference{
		SecretID: r.ID, SecretName: r.Name,
		File: &swarmtypes.SecretReferenceFileTarget{Name: r.Name, UID: uid, GID: uid, Mode: 0o400},
	}
}

// rootRef mounts the admin password secret r (colony_db_root or a token
// secret) where dbdump reads it, /run/secrets/colony_db_root.
func rootRef(r Ref) *swarmtypes.SecretReference {
	ref := secretRef(r, "0")
	ref.File.Name = kernel.DBRootSecret
	return ref
}

// settingsRef mounts the drop-in config r at target.
func settingsRef(r Ref, target string) *swarmtypes.ConfigReference {
	return &swarmtypes.ConfigReference{
		ConfigID: r.ID, ConfigName: r.Name,
		File: &swarmtypes.ConfigReferenceFileTarget{Name: target, UID: "33", GID: "33", Mode: 0o444},
	}
}

// runtimeOf is the runtime of a service with labels: kernel.RuntimeDrupal
// for services from before runtimes, or an unknown name.
func runtimeOf(labels map[string]string) kernel.Runtime {
	rt, err := kernel.RuntimeNamed(labels[labelRuntime])
	if err != nil {
		rt, _ = kernel.RuntimeNamed("")
	}
	return rt
}

func attach(names ...string) []swarmtypes.NetworkAttachmentConfig {
	var n []swarmtypes.NetworkAttachmentConfig
	for _, t := range names {
		n = append(n, swarmtypes.NetworkAttachmentConfig{Target: t})
	}
	return n
}

// mounts bind the codebase's directories of the container contract from
// the host: <dataDir>/<kind>/<codebase>.
func mounts(s codebase.Spec, dataDir string) []mount.Mount {
	var m []mount.Mount
	for _, k := range kernel.Mounts(s.Runtime, s.Docroot) {
		m = append(m, mount.Mount{Type: mount.TypeBind, Source: path.Join(dataDir, k.Kind, s.Name), Target: k.Target})
	}
	return m
}

var noHealth = &container.HealthConfig{Test: []string{"NONE"}}

// codebaseServiceSpec is the web service colony-cb-<name>: kernel's
// container contract on db, believing proxies. dataDir is the host data
// directory; the mounts follow adapters/localfs's layout.
func codebaseServiceSpec(s codebase.Spec, refs Refs, db kernel.Database, proxies []string, dataDir string) swarmtypes.ServiceSpec {
	s = withDefaults(s)
	rt := s.Runtime
	dir := ""
	if rt.InDocroot {
		dir = s.Docroot
	}
	return swarmtypes.ServiceSpec{
		Annotations: swarmtypes.Annotations{Name: webName(s.Name), Labels: map[string]string{labelCodebase: s.Name, labelRuntime: rt.Name}},
		TaskTemplate: swarmtypes.TaskSpec{
			ContainerSpec: &swarmtypes.ContainerSpec{
				Image:  s.Image,
				Dir:    dir,
				Labels: map[string]string{labelCodebase: s.Name},
				Env:    kernel.CodebaseEnv(s.Name, db, proxies),
				Secrets: append([]*swarmtypes.SecretReference{
					secretRef(refs.RegistryRO, "33"), secretRef(refs.DB, "33"), secretRef(refs.Salt, "33"),
				}, refs.Apps...),
				Configs: configs(rt, refs.Settings, refs.DBCA),
				Mounts:  mounts(s, dataDir),
				Healthcheck: &container.HealthConfig{
					Test:     []string{"CMD", "curl", "-fsS", "http://localhost:" + strconv.Itoa(s.Port) + kernel.HealthPath},
					Interval: 10 * time.Second, Retries: 3, StartPeriod: 30 * time.Second,
				},
			},
			Networks: attach(netEdge, netDB),
		},
		Mode: swarmtypes.ServiceMode{Replicated: &swarmtypes.ReplicatedService{Replicas: new(uint64(1))}},
		UpdateConfig: &swarmtypes.UpdateConfig{
			Parallelism: 1, Order: swarmtypes.UpdateOrderStartFirst,
			FailureAction: swarmtypes.UpdateFailureActionRollback, Monitor: 30 * time.Second,
		},
		RollbackConfig: &swarmtypes.UpdateConfig{Parallelism: 1, Order: swarmtypes.UpdateOrderStartFirst},
	}
}

// cronServiceSpec is colony-cron-<name>: the web template running the cron loop.
func cronServiceSpec(s codebase.Spec, refs Refs, db kernel.Database, proxies []string, dataDir string) swarmtypes.ServiceSpec {
	s = withDefaults(s)
	spec := codebaseServiceSpec(s, refs, db, proxies, dataDir)
	spec.Name = cronName(s.Name)
	cs := spec.TaskTemplate.ContainerSpec
	cs.Healthcheck = noHealth
	cs.User = kernel.WebUser
	cs.Command = kernel.CronLoop(s.Runtime, s.CronInterval)
	spec.TaskTemplate.Networks = attach(netDB)
	return spec
}

// asJob turns spec into a one-shot replicated job named colony-job-<random>.
func asJob(spec *swarmtypes.ServiceSpec) {
	spec.Name = "colony-job-" + kernel.RandomHex(6)
	spec.Mode = swarmtypes.ServiceMode{ReplicatedJob: &swarmtypes.ReplicatedJob{MaxConcurrent: new(uint64(1)), TotalCompletions: new(uint64(1))}}
	spec.TaskTemplate.RestartPolicy = &swarmtypes.RestartPolicy{Condition: swarmtypes.RestartPolicyConditionNone}
	spec.TaskTemplate.ContainerSpec.Healthcheck = noHealth
	spec.UpdateConfig, spec.RollbackConfig, spec.EndpointSpec = nil, nil, nil
}

// cliJobSpec runs cmd with base's task template. base is not modified.
func cliJobSpec(base swarmtypes.ServiceSpec, cmd []string) swarmtypes.ServiceSpec {
	spec := base
	cs := *base.TaskTemplate.ContainerSpec
	cs.Command = cmd
	cs.Args = nil
	cs.User = kernel.WebUser
	spec.TaskTemplate.ContainerSpec = &cs
	labels := map[string]string{}
	for k, v := range base.Labels {
		labels[k] = v
	}
	spec.Labels = labels
	asJob(&spec)
	return spec
}

// dbJobSpec runs cmd in db's client image on colony-db, pinned to a manager,
// with kernel.DBEnv and COLONY_DB_USER, the admin.
func dbJobSpec(db kernel.Database, refs DBRefs, dataDir string, cmd []string) swarmtypes.ServiceSpec {
	var cfgs []*swarmtypes.ConfigReference
	if refs.CA.ID != "" {
		cfgs = append(cfgs, caRef(refs.CA))
	}
	spec := swarmtypes.ServiceSpec{TaskTemplate: swarmtypes.TaskSpec{
		ContainerSpec: &swarmtypes.ContainerSpec{
			Image:   db.Image,
			Command: cmd,
			Env:     append(kernel.DBEnv(db), "COLONY_DB_USER="+db.User),
			Configs: cfgs,
			Secrets: []*swarmtypes.SecretReference{rootRef(refs.Root)},
			Mounts:  []mount.Mount{{Type: mount.TypeBind, Source: path.Join(dataDir, "backups"), Target: "/backups"}},
		},
		Placement: &swarmtypes.Placement{Constraints: []string{"node.role == manager"}},
		Networks:  attach(netDB),
	}}
	asJob(&spec)
	return spec
}
