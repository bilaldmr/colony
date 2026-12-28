package k8s

import (
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
)

// Volumes of every pod: the data claim, the secrets (projected at
// /run/secrets under their Swarm names) and one per ConfigMap.
const (
	volData    = "data"
	volSecrets = "secrets"
	volDropIn  = "dropin"
	volCA      = "db-ca"
	secretKey  = "value" // the key of every Secret's value
	configKey  = "data"  // the key of every ConfigMap's data
	webUID     = 33      // kernel.WebUser
)

// Refs are what a codebase's pods mount besides the claim: the codebase's
// secrets by their Swarm name, the drop-in and CA ConfigMaps ("" = none)
// and the application secrets, by their file name under /run/secrets.
type Refs struct {
	Secrets      []string
	DropIn, DBCA string
	Apps         map[string]string // target -> Secret
}

func withDefaults(s codebase.Spec) codebase.Spec {
	if s.Runtime.Name == "" {
		s.Runtime, _ = kernel.RuntimeNamed("")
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

// runtimeOf is the runtime named by labels: kernel.RuntimeDrupal for an unknown one.
func runtimeOf(labels map[string]string) kernel.Runtime {
	rt, err := kernel.RuntimeNamed(labels[labelRuntime])
	if err != nil {
		rt, _ = kernel.RuntimeNamed("")
	}
	return rt
}

// env turns KEY=value pairs into container variables.
func env(pairs []string) []corev1.EnvVar {
	out := make([]corev1.EnvVar, len(pairs))
	for i, p := range pairs {
		k, v, _ := strings.Cut(p, "=")
		out[i] = corev1.EnvVar{Name: k, Value: v}
	}
	return out
}

// secretFile projects key value of Secret obj at /run/secrets/<file>.
func secretFile(obj, file string) corev1.VolumeProjection {
	return corev1.VolumeProjection{Secret: &corev1.SecretProjection{
		LocalObjectReference: corev1.LocalObjectReference{Name: obj},
		Items:                []corev1.KeyToPath{{Key: secretKey, Path: file}},
	}}
}

// secretsVolume projects the codebase secrets (by Swarm name) and the
// application secrets (target -> Secret) into /run/secrets.
// ponytail: 0444, not Swarm's 0400 owned by www-data: projected files are
// root's, and an fsGroup would chown the whole data claim. Only the
// codebase's own processes run in the pod.
func secretsVolume(names []string, apps map[string]string) corev1.Volume {
	var src []corev1.VolumeProjection
	for _, n := range names {
		src = append(src, secretFile(objName(n), n))
	}
	for _, t := range slices.Sorted(maps.Keys(apps)) {
		src = append(src, secretFile(apps[t], t))
	}
	return corev1.Volume{Name: volSecrets, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		Sources: src, DefaultMode: new(int32(0o444)),
	}}}
}

// configVolume mounts ConfigMap cm as a volume named name.
func configVolume(name, cm string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: cm}, DefaultMode: new(int32(0o444)),
	}}}
}

func claimVolume(claim string) corev1.Volume {
	return corev1.Volume{Name: volData, VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
	}}
}

// configs adds the drop-in and CA ConfigMaps, if any, to the pod spec.
func configs(p *corev1.PodSpec, c *corev1.Container, dropIn, dropInPath, ca string) {
	if dropIn != "" {
		p.Volumes = append(p.Volumes, configVolume(volDropIn, dropIn))
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: volDropIn, MountPath: dropInPath, SubPath: configKey, ReadOnly: true})
	}
	if ca != "" {
		p.Volumes = append(p.Volumes, configVolume(volCA, ca))
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: volCA, MountPath: kernel.CATarget, SubPath: configKey, ReadOnly: true})
	}
}

func labels(cb, role string, rt kernel.Runtime) map[string]string {
	return map[string]string{labelCodebase: cb, labelRole: role, labelRuntime: rt.Name}
}

// podSpec has vols and no API token: the applications do not talk to the
// cluster (and the token's mount would sit inside /run/secrets).
func podSpec(vols ...corev1.Volume) corev1.PodSpec {
	// No service links either: a Service named colony-db would set COLONY_DB_PORT.
	return corev1.PodSpec{Volumes: vols, AutomountServiceAccountToken: new(false), EnableServiceLinks: new(false)}
}

// podTemplate is a web pod of codebase s: kernel's container contract on
// db, believing proxies, its directories from the claim.
func podTemplate(s codebase.Spec, refs Refs, db kernel.Database, proxies []string, claim string) corev1.PodTemplateSpec {
	s = withDefaults(s)
	rt := s.Runtime
	port := int32(s.Port) //nolint:gosec // 1-65535: codebase.Service checks it
	dir := ""
	if rt.InDocroot {
		dir = s.Docroot
	}
	c := corev1.Container{
		Name: "web", Image: s.Image, WorkingDir: dir, ImagePullPolicy: corev1.PullAlways,
		Env:          env(kernel.CodebaseEnv(s.Name, db, proxies)),
		Ports:        []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
		VolumeMounts: []corev1.VolumeMount{{Name: volSecrets, MountPath: "/run/secrets", ReadOnly: true}},
	}
	for _, m := range kernel.Mounts(rt, s.Docroot) {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: volData, MountPath: m.Target, SubPath: path.Join(m.Kind, s.Name)})
	}
	probe := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
		Path: kernel.HealthPath, Port: intstr.FromInt32(port),
	}}, PeriodSeconds: 10, FailureThreshold: 3}
	c.ReadinessProbe = probe
	live := *probe
	live.InitialDelaySeconds = 30
	c.LivenessProbe = &live
	p := podSpec(claimVolume(claim), secretsVolume(refs.Secrets, refs.Apps))
	configs(&p, &c, refs.DropIn, rt.DropIn, refs.DBCA)
	p.Containers = []corev1.Container{c}
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels(s.Name, "web", rt)}, Spec: p}
}

// cronTemplate is t running the cron loop as kernel.WebUser.
func cronTemplate(s codebase.Spec, t corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	s = withDefaults(s)
	t = *t.DeepCopy()
	t.Labels[labelRole] = "cron"
	c := &t.Spec.Containers[0]
	c.Command = kernel.CronLoop(s.Runtime, s.CronInterval)
	asWebUser(c)
	return t
}

// asWebUser runs c as kernel.WebUser, without probes (a CLI, not a server).
func asWebUser(c *corev1.Container) {
	c.ReadinessProbe, c.LivenessProbe, c.Ports = nil, nil, nil
	c.SecurityContext = &corev1.SecurityContext{RunAsUser: new(int64(webUID)), RunAsGroup: new(int64(webUID))}
}

// deployment is name running template: one replica; web rolls new pods in
// before old ones go, cron replaces its one pod.
func deployment(name, cb, role string, template corev1.PodTemplateSpec) *appsv1.Deployment {
	strategy := appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	if role == "web" {
		strategy = appsv1.DeploymentStrategy{
			Type:          appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: new(intstr.FromInt32(0)), MaxSurge: new(intstr.FromInt32(1))},
		}
	}
	bump(&template)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: template.Labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: new(int32(1)),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{labelCodebase: cb, labelRole: role}},
			Template: template, Strategy: strategy,
			ProgressDeadlineSeconds: new(int32(waitTimeout / time.Second)), //nolint:gosec // minutes
		},
	}
}

// service is colony-cb-<cb> on port: the address Traefik's colony.yml uses.
func service(cb string, port int) *corev1.Service {
	p := int32(port) //nolint:gosec // 1-65535: codebase.Service checks it
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: webName(cb), Labels: map[string]string{labelCodebase: cb}},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{labelCodebase: cb, labelRole: "web"},
			Ports:    []corev1.ServicePort{{Name: "http", Port: p, TargetPort: intstr.FromInt32(p)}},
		},
	}
}

// job runs template once as colony-job-<random>; it removes itself an hour
// after it ends, should the CLI not get to it.
func job(template corev1.PodTemplateSpec) *batchv1.Job {
	template = *template.DeepCopy()
	template.Labels[labelRole] = "job"
	template.Spec.RestartPolicy = corev1.RestartPolicyNever
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "colony-job-" + kernel.RandomHex(6), Labels: template.Labels},
		Spec:       batchv1.JobSpec{Template: template, BackoffLimit: new(int32(0)), TTLSecondsAfterFinished: new(int32(3600))},
	}
}

// cliTemplate is the web template t running cmd as kernel.WebUser.
func cliTemplate(t corev1.PodTemplateSpec, cmd []string) corev1.PodTemplateSpec {
	t = *t.DeepCopy()
	c := &t.Spec.Containers[0]
	c.Command, c.Args = cmd, nil
	asWebUser(c)
	return t
}

// dbTemplate runs cmd in db's client image with kernel.DBEnv and
// COLONY_DB_USER, the admin password secret root at
// /run/secrets/colony_db_root and backups/ of the claim at /backups.
func dbTemplate(db kernel.Database, root, ca, claim string, cmd []string) corev1.PodTemplateSpec {
	c := corev1.Container{
		Name: "db", Image: db.Image, Command: cmd,
		Env: env(append(kernel.DBEnv(db), "COLONY_DB_USER="+db.User)),
		VolumeMounts: []corev1.VolumeMount{
			{Name: volSecrets, MountPath: "/run/secrets", ReadOnly: true},
			{Name: volData, MountPath: "/backups", SubPath: "backups"},
		},
	}
	p := podSpec(claimVolume(claim), corev1.Volume{Name: volSecrets, VolumeSource: corev1.VolumeSource{
		Projected: &corev1.ProjectedVolumeSource{
			Sources:     []corev1.VolumeProjection{secretFile(root, kernel.DBRootSecret)},
			DefaultMode: new(int32(0o400)),
		},
	}})
	configs(&p, &c, "", "", ca)
	p.Containers = []corev1.Container{c}
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{labelRole: "db"}}, Spec: p}
}
