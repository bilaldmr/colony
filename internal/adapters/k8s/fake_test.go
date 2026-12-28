package k8s

import (
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/bilaldmr/colony/internal/kernel"
)

var errBoom = errors.New("boom")

// cluster is a fake API server: Deployments report ready unless their image
// is bad (then their progress deadline passed), and every Job gets a pod
// with status pod whose log is logs.
type cluster struct {
	*fake.Clientset
	bad  map[string]bool
	pod  corev1.PodStatus
	logs string
}

const ns = "colony"

func newCluster(t *testing.T) (*cluster, *Orchestrator) {
	t.Helper()
	fastPolls(t, time.Second)
	c := &cluster{
		Clientset: fake.NewClientset(), bad: map[string]bool{}, logs: "out\n",
		pod: corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
	tr := c.Tracker()
	c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		obj, err := tr.Get(appsv1.SchemeGroupVersion.WithResource("deployments"), a.GetNamespace(), a.(k8stesting.GetAction).GetName())
		if err != nil {
			return true, nil, err
		}
		d := obj.(*appsv1.Deployment).DeepCopy()
		d.Generation, d.Status.ObservedGeneration = 1, 1
		if c.bad[d.Spec.Template.Spec.Containers[0].Image] {
			d.Status.Conditions = []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse,
				Reason: "ProgressDeadlineExceeded", Message: "timed out",
			}}
		} else {
			d.Status.UpdatedReplicas, d.Status.Replicas, d.Status.AvailableReplicas = 1, 1, 1
		}
		return true, d, nil
	})
	c.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		j := jobOf(a)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: j.Name + "-p", Namespace: ns,
			Labels: map[string]string{"batch.kubernetes.io/job-name": j.Name},
		}, Spec: j.Spec.Template.Spec, Status: c.pod}
		return false, nil, tr.Add(pod)
	})
	c.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() == "log" {
			return true, &runtime.Unknown{Raw: []byte(c.logs)}, nil
		}
		return false, nil, nil
	})
	o := &Orchestrator{cli: c, ns: ns, claim: "colony-data", db: kernel.Database{
		Engine: kernel.DBMariaDB, Host: "db.example", Port: 3306,
		User: "admin", Image: "mariadb:11.8.10",
	}}
	return c, o
}

// fail makes verb on resource fail (subresource "" or as named).
func (c *cluster) fail(verb, resource string) {
	c.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errBoom })
}

// failNth makes the n-th (1-based) verb on resource fail.
func (c *cluster) failNth(verb, resource string, n int) {
	calls := 0
	c.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == n {
			return true, nil, errBoom
		}
		return false, nil, nil
	})
}

func fastPolls(t *testing.T, timeout time.Duration) {
	t.Helper()
	wt, pi := waitTimeout, pollInterval
	waitTimeout, pollInterval = timeout, time.Millisecond
	t.Cleanup(func() { waitTimeout, pollInterval = wt, pi })
}

// secrets creates the Secrets a codebase's pods mount.
func secrets(t *testing.T, o *Orchestrator, cb string) {
	t.Helper()
	for _, n := range codebaseSecrets(cb) {
		if _, err := o.EnsureSecret(t.Context(), n, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
}

func deploymentOf(t *testing.T, c kubernetes.Interface, name string) *appsv1.Deployment {
	t.Helper()
	d, err := c.AppsV1().Deployments(ns).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func jobOf(a k8stesting.Action) *batchv1.Job {
	return a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
}
