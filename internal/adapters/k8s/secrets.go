package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/secret"
	"github.com/bilaldmr/colony/runtimes/drupal"
	"github.com/bilaldmr/colony/runtimes/wordpress"
)

// Application secrets are Secrets named colony-app-<random>; what they are
// is in their labels, as on Swarm. Their creation time, to the nanosecond,
// is an annotation: the newest version of each is mounted.
const (
	appPrefix   = "colony-app-"
	labelSite   = "colony.site"
	labelSecret = "colony.secret"
	kindApp     = "app"
	kindToken   = "db-token"
	annCreated  = "colony.created"
)

// EnsureSecret creates Secret name (a Swarm-style name) if missing; an
// existing one keeps its value, as Swarm's immutable secrets do. It is not
// marked immutable: the kubelet keeps serving the value of a removed
// immutable Secret to pods that mount a new one of the same name.
func (o *Orchestrator) EnsureSecret(ctx context.Context, name string, value []byte) (bool, error) {
	_, err := o.cli.CoreV1().Secrets(o.ns).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: objName(name)}, Data: map[string][]byte{secretKey: value},
	}, metav1.CreateOptions{})
	switch {
	case err == nil:
		return true, nil
	case alreadyExists(err):
		return false, nil
	}
	return false, err
}

// RemoveSecret removes Secret name; a missing one is not an error.
func (o *Orchestrator) RemoveSecret(ctx context.Context, name string) error {
	return o.remove(o.cli.CoreV1().Secrets(o.ns).Delete(ctx, objName(name), metav1.DeleteOptions{}))
}

// remove is err of a delete, nil when the object was already gone.
func (o *Orchestrator) remove(err error) error {
	if notFound(err) {
		return nil
	}
	return err
}

// secret checks that Secret name (Swarm-style) exists.
func (o *Orchestrator) secret(ctx context.Context, name string) error {
	_, err := o.cli.CoreV1().Secrets(o.ns).Get(ctx, objName(name), metav1.GetOptions{})
	if notFound(err) {
		return errors.New("secret " + name + " does not exist")
	}
	return err
}

// dropIns are the drop-ins by runtime.
var dropIns = map[string][]byte{kernel.RuntimeDrupal: drupal.SettingsPHP, kernel.RuntimeWordPress: wordpress.ConfigPHP}

// settingsConfig is the ConfigMap of rt's current drop-in, created if
// missing; "" for a runtime without one.
func (o *Orchestrator) settingsConfig(ctx context.Context, rt kernel.Runtime) (string, error) {
	b, ok := dropIns[rt.Name]
	if !ok {
		return "", nil
	}
	return o.config(ctx, "colony-settings-", b)
}

// caConfig is the ConfigMap of the database's CA bundle, read from the
// admin's filesystem; "" when there is none.
func (o *Orchestrator) caConfig(ctx context.Context) (string, error) {
	if o.db.CAFile == "" {
		return "", nil
	}
	b, err := os.ReadFile(o.db.CAFile)
	if err != nil {
		return "", err
	}
	return o.config(ctx, "colony-db-ca-", b)
}

// config is the ConfigMap prefix<hash of data>, created if missing: named
// after its content, it never changes under a running pod.
func (o *Orchestrator) config(ctx context.Context, prefix string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	name := prefix + hex.EncodeToString(sum[:])[:12]
	_, err := o.cli.CoreV1().ConfigMaps(o.ns).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name}, BinaryData: map[string][]byte{configKey: data}, Immutable: new(true),
	}, metav1.CreateOptions{})
	if err != nil && !alreadyExists(err) {
		return "", err
	}
	return name, nil
}

// appTarget is the file name under /run/secrets read by colony_app_secret()
// in the drop-in: colony_app.<site>.<NAME>, or colony_app._.<NAME> codebase-wide.
func appTarget(site, name string) string {
	if site == "" {
		site = "_"
	}
	return "colony_app." + site + "." + name
}

func (o *Orchestrator) CreateAppSecret(ctx context.Context, s secret.Secret, value []byte) error {
	_, err := o.cli.CoreV1().Secrets(o.ns).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        appPrefix + kernel.RandomHex(10),
			Labels:      map[string]string{labelKind: kindApp, labelCodebase: s.Codebase, labelSite: s.Site, labelSecret: s.Name},
			Annotations: map[string]string{annCreated: now().UTC().Format(time.RFC3339Nano)},
		},
		Data: map[string][]byte{secretKey: value}, Immutable: new(true),
	}, metav1.CreateOptions{})
	return err
}

// listApp is the application secrets of codebase ("" = all).
func (o *Orchestrator) listApp(ctx context.Context, codebase string) ([]corev1.Secret, error) {
	sel := labelKind + "=" + kindApp
	if codebase != "" {
		sel += "," + labelCodebase + "=" + codebase
	}
	res, err := o.cli.CoreV1().Secrets(o.ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func toSecret(x corev1.Secret) secret.Secret {
	l := x.Labels
	created, err := time.Parse(time.RFC3339Nano, x.Annotations[annCreated])
	if err != nil {
		created = x.CreationTimestamp.Time
	}
	return secret.Secret{ID: x.Name, Codebase: l[labelCodebase], Site: l[labelSite], Name: l[labelSecret], CreatedAt: created}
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
	return o.remove(o.cli.CoreV1().Secrets(o.ns).Delete(ctx, id, metav1.DeleteOptions{}))
}

// appRefs maps each application secret of codebase, by file name under
// /run/secrets, to its newest version, leaving out the ids in skip.
func (o *Orchestrator) appRefs(ctx context.Context, codebase string, skip ...string) (map[string]string, error) {
	items, err := o.listApp(ctx, codebase)
	if err != nil {
		return nil, err
	}
	skipped := map[string]bool{}
	for _, id := range skip {
		skipped[id] = true
	}
	newest := map[string]secret.Secret{}
	for _, x := range items {
		s := toSecret(x)
		t := appTarget(s.Site, s.Name)
		if cur, ok := newest[t]; !skipped[s.ID] && (!ok || s.CreatedAt.After(cur.CreatedAt)) {
			newest[t] = s
		}
	}
	refs := make(map[string]string, len(newest))
	for t, s := range newest {
		refs[t] = s.ID
	}
	return refs, nil
}

// SyncAppSecrets mounts the newest application secrets into both
// Deployments of codebase (image, cron loop and the rest stay) and waits
// for the web rollout.
func (o *Orchestrator) SyncAppSecrets(ctx context.Context, codebase string, skip ...string) error {
	apps, err := o.appRefs(ctx, codebase, skip...)
	if err != nil {
		return err
	}
	for _, name := range []string{cronName(codebase), webName(codebase)} {
		d, err := o.cli.AppsV1().Deployments(o.ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		t := *d.Spec.Template.DeepCopy()
		for i, v := range t.Spec.Volumes {
			if v.Name == volSecrets {
				t.Spec.Volumes[i] = secretsVolume(codebaseSecrets(codebase), apps)
			}
		}
		if err := o.rollout(ctx, d, t, name == webName(codebase)); err != nil {
			return err
		}
	}
	return nil
}

// codebaseSecrets are the Secrets every pod of codebase mounts, by Swarm name.
func codebaseSecrets(codebase string) []string {
	return []string{kernel.RegistryROSecret, kernel.CodebaseDBSecret(codebase), kernel.CodebaseSaltSecret(codebase)}
}

// removeAppSecrets removes every application secret of a removed codebase.
func (o *Orchestrator) removeAppSecrets(ctx context.Context, codebase string) error {
	items, err := o.listApp(ctx, codebase)
	if err != nil {
		return err
	}
	for _, x := range items {
		if err := o.RemoveAppSecret(ctx, x.Name); err != nil {
			return err
		}
	}
	return nil
}
