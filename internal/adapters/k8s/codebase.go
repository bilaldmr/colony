package k8s

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bilaldmr/colony/internal/codebase"
)

// UpsertCodebase creates or updates colony-cb-<name> (Deployment and
// Service) and colony-cron-<name> and waits until the web pods are ready; a
// failed update is rolled back.
func (o *Orchestrator) UpsertCodebase(ctx context.Context, s codebase.Spec) error {
	s = withDefaults(s)
	refs := Refs{Secrets: codebaseSecrets(s.Name)}
	for _, n := range refs.Secrets {
		if err := o.secret(ctx, n); err != nil {
			return err
		}
	}
	var err error
	if refs.DropIn, err = o.settingsConfig(ctx, s.Runtime); err != nil {
		return err
	}
	if refs.DBCA, err = o.caConfig(ctx); err != nil {
		return err
	}
	if refs.Apps, err = o.appRefs(ctx, s.Name); err != nil {
		return err
	}
	web := podTemplate(s, refs, o.db, o.TrustedProxies, o.claim)
	if err := o.upsert(ctx, webName(s.Name), s.Name, "web", web); err != nil {
		return err
	}
	if err := o.upsertService(ctx, service(s.Name, s.Port)); err != nil {
		return err
	}
	return o.upsert(ctx, cronName(s.Name), s.Name, "cron", cronTemplate(s, web))
}

// upsert creates Deployment name or rolls it to template; web waits.
func (o *Orchestrator) upsert(ctx context.Context, name, cb, role string, template corev1.PodTemplateSpec) error {
	ds := o.cli.AppsV1().Deployments(o.ns)
	cur, err := ds.Get(ctx, name, metav1.GetOptions{})
	if notFound(err) {
		if _, err := ds.Create(ctx, deployment(name, cb, role, template), metav1.CreateOptions{}); err != nil || role != "web" {
			return err
		}
		return o.waitRollout(ctx, name)
	}
	if err != nil {
		return err
	}
	return o.rollout(ctx, cur, template, role == "web")
}

func (o *Orchestrator) upsertService(ctx context.Context, svc *corev1.Service) error {
	ss := o.cli.CoreV1().Services(o.ns)
	cur, err := ss.Get(ctx, svc.Name, metav1.GetOptions{})
	if notFound(err) {
		_, err = ss.Create(ctx, svc, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	cur.Spec.Ports, cur.Spec.Selector = svc.Spec.Ports, svc.Spec.Selector
	_, err = ss.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

// UpdateImage rolls colony-cb-<codebase> to image and waits; rolled back on failure.
func (o *Orchestrator) UpdateImage(ctx context.Context, codebase, image string) error {
	return o.setImage(ctx, webName(codebase), image, true)
}

// UpdateCronImage points colony-cron-<codebase> at image; it does not wait.
func (o *Orchestrator) UpdateCronImage(ctx context.Context, codebase, image string) error {
	return o.setImage(ctx, cronName(codebase), image, false)
}

// setImage sets the image of Deployment name and points it at the current
// drop-in and CA ConfigMaps, so the drop-in follows the CLI version.
func (o *Orchestrator) setImage(ctx context.Context, name, image string, wait bool) error {
	d, err := o.cli.AppsV1().Deployments(o.ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	rt := runtimeOf(d.Spec.Template.Labels)
	dropIn, err := o.settingsConfig(ctx, rt)
	if err != nil {
		return err
	}
	ca, err := o.caConfig(ctx)
	if err != nil {
		return err
	}
	t := *d.Spec.Template.DeepCopy()
	c := &t.Spec.Containers[0]
	c.Image = image
	isConfig := func(name string) bool { return name == volDropIn || name == volCA }
	t.Spec.Volumes = slices.DeleteFunc(t.Spec.Volumes, func(v corev1.Volume) bool { return isConfig(v.Name) })
	c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return isConfig(m.Name) })
	configs(&t.Spec, c, dropIn, rt.DropIn, ca)
	return o.rollout(ctx, d, t, wait)
}

// RemoveCodebase removes the Deployments, the Service and the application
// secrets of a codebase; missing ones are skipped.
func (o *Orchestrator) RemoveCodebase(ctx context.Context, name string) error {
	for _, n := range []string{cronName(name), webName(name)} {
		if err := o.remove(o.cli.AppsV1().Deployments(o.ns).Delete(ctx, n, metav1.DeleteOptions{})); err != nil {
			return err
		}
	}
	if err := o.remove(o.cli.CoreV1().Services(o.ns).Delete(ctx, webName(name), metav1.DeleteOptions{})); err != nil {
		return err
	}
	return o.removeAppSecrets(ctx, name)
}
