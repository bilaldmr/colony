// Package k8s is the Kubernetes adapter: codebase Deployments and Services,
// Secrets, ConfigMaps and one-shot Jobs in one namespace, through the API
// server. It fills the same ports as adapters/swarm, on the container
// contract of internal/kernel/container.go.
package k8s

import (
	"context"
	"errors"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

const (
	labelCodebase = "colony.codebase"
	labelRuntime  = "colony.runtime"
	labelRole     = "colony.role" // web, cron or job: the Service selects web only
	labelKind     = "colony.kind"
	annRestart    = "colony.restarted" // bumped to start a rollout, as Swarm's ForceUpdate
)

// waitTimeout bounds every wait for a rollout or a job's pod to start.
var waitTimeout = 5 * time.Minute

// pollInterval is the delay between status polls.
var pollInterval = time.Second

// now is the clock of rollout and secret stamps.
var now = time.Now

// Orchestrator runs codebases and jobs in a namespace.
type Orchestrator struct {
	cli        kubernetes.Interface
	ns, claim  string
	db         kernel.Database
	dbPassword func(ctx context.Context) (string, error) // nil: the colony_db_root secret
	// TrustedProxies (CIDRs) reach the codebases as COLONY_TRUSTED_PROXIES.
	TrustedProxies []string
}

// newClient connects from inside the cluster, or with KUBECONFIG (or
// ~/.kube/config) outside it.
var newClient = func() (kubernetes.Interface, error) {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// New connects to the cluster. dbPassword, when set, makes the admin's
// password for each DB job (a short-lived token) in place of colony_db_root.
func New(k kernel.Kubernetes, db kernel.Database, dbPassword func(context.Context) (string, error)) (*Orchestrator, error) {
	if k.Namespace == "" || k.Claim == "" {
		return nil, errors.New("kubernetes: set namespace and claim")
	}
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	return &Orchestrator{cli: c, ns: k.Namespace, claim: k.Claim, db: db, dbPassword: dbPassword}, nil
}

// objName is a Swarm-style name (colony_cb_shop_db) as an object name:
// Kubernetes allows no underscores.
func objName(name string) string { return strings.ReplaceAll(name, "_", "-") }

func webName(cb string) string  { return "colony-cb-" + cb }
func cronName(cb string) string { return "colony-cron-" + cb }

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

// rolledOut reports whether every replica of d runs its current template; an
// error once its progress deadline passed.
func rolledOut(d *appsv1.Deployment) (bool, error) {
	if d.Status.ObservedGeneration < d.Generation {
		return false, nil // the conditions are of an earlier template
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse {
			return true, errors.New(c.Reason + ": " + c.Message)
		}
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	st := d.Status
	return st.UpdatedReplicas == want && st.Replicas == want && st.AvailableReplicas == want, nil
}

// waitRollout waits until deployment name has rolled out.
func (o *Orchestrator) waitRollout(ctx context.Context, name string) error {
	err := poll(ctx, name+" rollout", func() (bool, error) {
		d, err := o.cli.AppsV1().Deployments(o.ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return rolledOut(d)
	})
	if err != nil {
		return errs.Wrap(name, err)
	}
	return nil
}

// rollout updates deployment cur to template and waits; a rollout that does
// not finish is undone (the old pods kept serving: maxUnavailable is 0).
// wait false only starts it (cron).
func (o *Orchestrator) rollout(ctx context.Context, cur *appsv1.Deployment, template corev1.PodTemplateSpec, wait bool) error {
	prev := cur.Spec.Template
	bump(&template)
	cur.Spec.Template = template
	d, err := o.cli.AppsV1().Deployments(o.ns).Update(ctx, cur, metav1.UpdateOptions{})
	if err != nil || !wait {
		return err
	}
	if err := o.waitRollout(ctx, d.Name); err != nil {
		if uerr := o.undo(context.WithoutCancel(ctx), d.Name, prev); uerr != nil {
			return errors.New(err.Error() + "; rolling back failed too: " + uerr.Error())
		}
		return errors.New("the new pods did not become ready; rolled back to the previous version, which keeps serving (" +
			err.Error() + "); see kubectl -n " + o.ns + " describe deployment " + d.Name)
	}
	return nil
}

// undo puts template back on deployment name.
func (o *Orchestrator) undo(ctx context.Context, name string, template corev1.PodTemplateSpec) error {
	d, err := o.cli.AppsV1().Deployments(o.ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	d.Spec.Template = template
	_, err = o.cli.AppsV1().Deployments(o.ns).Update(ctx, d, metav1.UpdateOptions{})
	return err
}

// bump stamps t so applying it starts a rollout, even with nothing else
// changed (a re-pushed tag is pulled again: the pull policy is Always).
func bump(t *corev1.PodTemplateSpec) {
	if t.Annotations == nil {
		t.Annotations = map[string]string{}
	}
	t.Annotations[annRestart] = now().UTC().Format(time.RFC3339Nano)
}

// notFound reports a missing object.
func notFound(err error) bool { return apierrors.IsNotFound(err) }

// alreadyExists reports a create of an object that is there.
func alreadyExists(err error) bool { return apierrors.IsAlreadyExists(err) }
