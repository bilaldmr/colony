package k8s

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	k8stesting "k8s.io/client-go/testing"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/secret"
)

func TestNew(t *testing.T) {
	k := kernel.Kubernetes{Namespace: ns, Claim: "data"}
	if _, err := New(kernel.Kubernetes{Namespace: ns}, kernel.Database{}, nil); err == nil {
		t.Error("no claim: want error")
	}
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := New(k, kernel.Database{}, nil); err == nil {
		t.Error("no cluster: want error")
	}
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`), 0o600)
	t.Setenv("KUBECONFIG", cfg)
	o, err := New(k, kernel.Database{Host: "h"}, nil)
	if err != nil || o.ns != ns || o.claim != "data" || o.db.Host != "h" {
		t.Errorf("New = %+v, %v", o, err)
	}
}

func spec() codebase.Spec { return codebase.Spec{Name: "shop", Image: "reg/shop:1"} }

func TestUpsertCodebase(t *testing.T) {
	c, o := newCluster(t)
	ctx := t.Context()
	o.TrustedProxies = []string{"10.0.0.0/8"}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("CA"), 0o644)
	o.db.CAFile = ca
	secrets(t, o, "shop")
	if err := o.CreateAppSecret(ctx, secret.Secret{Codebase: "shop", Site: "blog", Name: "API_KEY"}, []byte("k")); err != nil {
		t.Fatal(err)
	}
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	web := deploymentOf(t, c, "colony-cb-shop")
	pod := web.Spec.Template.Spec
	ct := pod.Containers[0]
	if ct.Image != "reg/shop:1" || ct.WorkingDir != "/var/www/html/web" || ct.ImagePullPolicy != corev1.PullAlways ||
		ct.ReadinessProbe.HTTPGet.Path != kernel.HealthPath || *pod.AutomountServiceAccountToken || *pod.EnableServiceLinks ||
		web.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 || web.Spec.Template.Labels[labelRuntime] != "drupal" {
		t.Errorf("web: %+v", web.Spec)
	}
	envs := map[string]string{}
	for _, e := range ct.Env {
		envs[e.Name] = e.Value
	}
	if envs["COLONY_CODEBASE"] != "shop" || envs["COLONY_DB_HOST"] != "db.example" || envs["COLONY_TRUSTED_PROXIES"] != "10.0.0.0/8" || envs["COLONY_DB_CA"] != kernel.CATarget {
		t.Errorf("env: %v", envs)
	}
	mounts := map[string]string{}
	for _, m := range ct.VolumeMounts {
		mounts[m.MountPath] = m.Name + ":" + m.SubPath
	}
	if mounts["/var/www/html/web/sites/default/files"] != "data:files/shop" || mounts[kernel.PrivateTarget] != "data:private/shop" ||
		mounts[kernel.TempTarget] != "data:tmp/shop" || mounts["/etc/colony/colony.settings.php"] != "dropin:data" ||
		mounts[kernel.CATarget] != "db-ca:data" || mounts["/run/secrets"] != "secrets:" {
		t.Errorf("mounts: %v", mounts)
	}
	var files []string
	for _, v := range pod.Volumes {
		if v.Name == volSecrets {
			for _, s := range v.Projected.Sources {
				files = append(files, s.Secret.Name+"="+s.Secret.Items[0].Path)
			}
		}
	}
	if len(files) != 4 || files[0] != "colony-registry-ro=colony_registry_ro" || files[1] != "colony-cb-shop-db=colony_cb_shop_db" ||
		!strings.HasPrefix(files[3], appPrefix) || !strings.HasSuffix(files[3], "=colony_app.blog.API_KEY") {
		t.Errorf("secret files: %v", files)
	}
	cron := deploymentOf(t, c, "colony-cron-shop")
	cc := cron.Spec.Template.Spec.Containers[0]
	if cron.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || cc.ReadinessProbe != nil || *cc.SecurityContext.RunAsUser != webUID ||
		cc.Command[0] != "sh" || cron.Spec.Selector.MatchLabels[labelRole] != "cron" || !strings.Contains(cc.Command[2], "sleep 900") {
		t.Errorf("cron: %+v", cron.Spec)
	}
	svc, err := c.CoreV1().Services(ns).Get(ctx, "colony-cb-shop", metav1.GetOptions{})
	if err != nil || svc.Spec.Selector[labelRole] != "web" || svc.Spec.Ports[0].Port != 80 {
		t.Errorf("service: %+v %v", svc, err)
	}

	// Again, with another port: everything is updated in place.
	s := spec()
	s.Port, s.Runtime = 8080, mustRuntime(kernel.RuntimeDotnet)
	if err := o.UpsertCodebase(ctx, s); err != nil {
		t.Fatal(err)
	}
	svc, _ = c.CoreV1().Services(ns).Get(ctx, "colony-cb-shop", metav1.GetOptions{})
	ct = deploymentOf(t, c, "colony-cb-shop").Spec.Template.Spec.Containers[0]
	if svc.Spec.Ports[0].Port != 8080 || ct.WorkingDir != "" || ct.Ports[0].ContainerPort != 8080 {
		t.Errorf("update: %+v %+v", svc.Spec.Ports, ct)
	}
	for _, m := range ct.VolumeMounts {
		if m.Name == volDropIn {
			t.Error(".NET has no drop-in")
		}
	}
}

func mustRuntime(name string) kernel.Runtime {
	rt, err := kernel.RuntimeNamed(name)
	if err != nil {
		panic(err)
	}
	return rt
}

func TestUpsertCodebaseErrors(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	wantErr(t, o.UpsertCodebase(ctx, spec()), "secret colony_registry_ro does not exist")
	for _, tc := range []struct {
		name, want string
		setup      func(c *cluster, o *Orchestrator)
	}{
		{"secret lookup", "boom", func(c *cluster, _ *Orchestrator) { c.fail("get", "secrets") }},
		{"drop-in", "boom", func(c *cluster, _ *Orchestrator) { c.fail("create", "configmaps") }},
		{"ca", "no such file", func(_ *cluster, o *Orchestrator) { o.db.CAFile = "/nonexistent" }},
		{"app secrets", "boom", func(c *cluster, _ *Orchestrator) { c.fail("list", "secrets") }},
		{"web", "boom", func(c *cluster, _ *Orchestrator) { c.fail("create", "deployments") }},
		{"lookup", "boom", func(c *cluster, _ *Orchestrator) { c.failNth("get", "deployments", 1) }},
		{"service", "boom", func(c *cluster, _ *Orchestrator) { c.fail("create", "services") }},
		{"service lookup", "boom", func(c *cluster, _ *Orchestrator) { c.fail("get", "services") }},
		{"cron", "boom", func(c *cluster, _ *Orchestrator) { c.failNth("create", "deployments", 2) }},
		{"not ready", "ProgressDeadlineExceeded", func(c *cluster, _ *Orchestrator) { c.bad["reg/shop:1"] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, o := newCluster(t)
			secrets(t, o, "shop")
			tc.setup(c, o)
			wantErr(t, o.UpsertCodebase(ctx, spec()), tc.want)
		})
	}
	// A service that exists is updated; the update can fail.
	secrets(t, o, "shop")
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	c.fail("update", "services")
	wantErr(t, o.UpsertCodebase(ctx, spec()), "boom")
}

// A rollout that does not finish is undone; the old pods kept serving.
func TestRolloutUndone(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	secrets(t, o, "shop")
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	c.bad["reg/bad:2"] = true
	wantErr(t, o.UpdateImage(ctx, "shop", "reg/bad:2"), "rolled back to the previous version, which keeps serving (colony-cb-shop: ProgressDeadlineExceeded: timed out)")
	if img := deploymentOf(t, c, "colony-cb-shop").Spec.Template.Spec.Containers[0].Image; img != "reg/shop:1" {
		t.Errorf("image after undo: %s", img)
	}
	// The undo itself fails.
	c.failNth("update", "deployments", 2)
	wantErr(t, o.UpdateImage(ctx, "shop", "reg/bad:2"), "rolling back failed too: boom")
	c.failNth("get", "deployments", 3)
	wantErr(t, o.UpdateImage(ctx, "shop", "reg/bad:2"), "rolling back failed too: boom")
}

func TestUpdateImage(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	secrets(t, o, "shop")
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	before := deploymentOf(t, c, "colony-cb-shop").Spec.Template.Annotations[annRestart]
	now = func() time.Time { return time.Now().Add(time.Hour) }
	t.Cleanup(func() { now = time.Now })
	// The drop-in follows the CLI, and the CA bundle its file.
	dropIns[kernel.RuntimeDrupal] = append(slices.Clone(dropIns[kernel.RuntimeDrupal]), '\n')
	t.Cleanup(func() {
		dropIns[kernel.RuntimeDrupal] = dropIns[kernel.RuntimeDrupal][:len(dropIns[kernel.RuntimeDrupal])-1]
	})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("CA2"), 0o644)
	o.db.CAFile = ca
	if err := o.UpdateImage(ctx, "shop", "reg/shop:2"); err != nil {
		t.Fatal(err)
	}
	if err := o.UpdateCronImage(ctx, "shop", "reg/shop:2"); err != nil {
		t.Fatal(err)
	}
	web := deploymentOf(t, c, "colony-cb-shop").Spec.Template
	if web.Spec.Containers[0].Image != "reg/shop:2" || web.Annotations[annRestart] == before {
		t.Errorf("web: %+v", web)
	}
	vols := map[string]string{}
	for _, v := range web.Spec.Volumes {
		if v.ConfigMap != nil {
			vols[v.Name] = v.ConfigMap.Name
		}
	}
	want, _ := o.settingsConfig(ctx, mustRuntime(""))
	if vols[volDropIn] != want || !strings.HasPrefix(vols[volCA], "colony-db-ca-") {
		t.Errorf("configs: %v, want drop-in %s", vols, want)
	}
	if deploymentOf(t, c, "colony-cron-shop").Spec.Template.Spec.Containers[0].Image != "reg/shop:2" {
		t.Error("cron image")
	}

	for _, tc := range []struct {
		name, want string
		setup      func(c *cluster, o *Orchestrator)
	}{
		{"missing", "not found", func(c *cluster, _ *Orchestrator) {
			c.AppsV1().Deployments(ns).Delete(ctx, "colony-cb-shop", metav1.DeleteOptions{})
		}},
		{"drop-in", "boom", func(c *cluster, _ *Orchestrator) { c.fail("create", "configmaps") }},
		{"ca", "no such file", func(_ *cluster, o *Orchestrator) { o.db.CAFile = "/nonexistent" }},
		{"update", "boom", func(c *cluster, _ *Orchestrator) { c.fail("update", "deployments") }},
		{"wait", "boom", func(c *cluster, _ *Orchestrator) { c.failNth("get", "deployments", 2) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, o := newCluster(t)
			secrets(t, o, "shop")
			if err := o.UpsertCodebase(ctx, spec()); err != nil {
				t.Fatal(err)
			}
			tc.setup(c, o)
			wantErr(t, o.UpdateImage(ctx, "shop", "reg/shop:2"), tc.want)
		})
	}
}

func TestRemoveCodebase(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	if err := o.RemoveCodebase(ctx, "shop"); err != nil {
		t.Errorf("nothing there: %v", err)
	}
	secrets(t, o, "shop")
	o.CreateAppSecret(ctx, secret.Secret{Codebase: "shop", Name: "K"}, []byte("v"))
	o.CreateAppSecret(ctx, secret.Secret{Codebase: "other", Name: "K"}, []byte("v"))
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveCodebase(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	ds, _ := c.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	svcs, _ := c.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
	left, _ := o.ListAppSecrets(ctx, "")
	if len(ds.Items) != 0 || len(svcs.Items) != 0 || len(left) != 1 || left[0].Codebase != "other" {
		t.Errorf("left: %d deployments, %d services, secrets %+v", len(ds.Items), len(svcs.Items), left)
	}
	for _, tc := range []struct{ verb, resource string }{
		{"delete", "deployments"}, {"delete", "services"}, {"list", "secrets"}, {"delete", "secrets"},
	} {
		c, o := newCluster(t)
		o.CreateAppSecret(ctx, secret.Secret{Codebase: "shop", Name: "K"}, []byte("v"))
		c.fail(tc.verb, tc.resource)
		wantErr(t, o.RemoveCodebase(ctx, "shop"), "boom")
	}
}

func TestSecrets(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	if made, err := o.EnsureSecret(ctx, "colony_db_root", []byte("a")); !made || err != nil {
		t.Fatalf("create: %v %v", made, err)
	}
	if made, err := o.EnsureSecret(ctx, "colony_db_root", []byte("b")); made || err != nil {
		t.Fatalf("again: %v %v", made, err)
	}
	s, _ := c.CoreV1().Secrets(ns).Get(ctx, "colony-db-root", metav1.GetOptions{})
	if string(s.Data[secretKey]) != "a" || s.Immutable != nil {
		t.Errorf("secret: %+v", s)
	}
	if err := o.RemoveSecret(ctx, "colony_db_root"); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveSecret(ctx, "colony_db_root"); err != nil {
		t.Errorf("missing: %v", err)
	}
	c.fail("create", "secrets")
	if _, err := o.EnsureSecret(ctx, "x", nil); err == nil {
		t.Error("create: want error")
	}
	c.fail("delete", "secrets")
	wantErr(t, o.RemoveSecret(ctx, "x"), "boom")
}

func TestConfigs(t *testing.T) {
	ctx := t.Context()
	_, o := newCluster(t)
	if name, err := o.settingsConfig(ctx, mustRuntime(kernel.RuntimeDotnet)); name != "" || err != nil {
		t.Errorf(".NET: %q %v", name, err)
	}
	if name, err := o.caConfig(ctx); name != "" || err != nil {
		t.Errorf("no CA: %q %v", name, err)
	}
	a, _ := o.config(ctx, "p-", []byte("x"))
	b, err := o.config(ctx, "p-", []byte("x"))
	if a != b || err != nil || !strings.HasPrefix(a, "p-") || len(a) != 14 {
		t.Errorf("config: %q %q %v", a, b, err)
	}
}

func TestAppSecrets(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	secrets(t, o, "shop")
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	for i, s := range []secret.Secret{{Codebase: "shop", Name: "K"}, {Codebase: "shop", Name: "K"}, {Codebase: "shop", Site: "blog", Name: "K"}} {
		now = func() time.Time { return t0.Add(time.Duration(i)) } // within one second: the annotation orders them
		if err := o.CreateAppSecret(ctx, s, []byte{byte('a' + i)}); err != nil {
			t.Fatal(err)
		}
	}
	now = time.Now
	all, err := o.ListAppSecrets(ctx, "shop")
	if err != nil || len(all) != 3 {
		t.Fatalf("list: %+v %v", all, err)
	}
	slices.SortFunc(all, func(a, b secret.Secret) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if all[0].Name != "K" || all[0].CreatedAt != t0 || all[2].Site != "blog" {
		t.Errorf("list: %+v", all)
	}
	refs, _ := o.appRefs(ctx, "shop")
	if len(refs) != 2 || refs["colony_app._.K"] != all[1].ID || refs["colony_app.blog.K"] != all[2].ID {
		t.Errorf("newest: %v", refs)
	}
	refs, _ = o.appRefs(ctx, "shop", all[1].ID)
	if refs["colony_app._.K"] != all[0].ID {
		t.Errorf("skip: %v", refs)
	}
	if err := o.SyncAppSecrets(ctx, "shop", all[1].ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"colony-cb-shop", "colony-cron-shop"} {
		var got []string
		for _, v := range deploymentOf(t, c, name).Spec.Template.Spec.Volumes {
			if v.Name == volSecrets {
				for _, s := range v.Projected.Sources {
					got = append(got, s.Secret.Name)
				}
			}
		}
		if len(got) != 5 || !slices.Contains(got, all[0].ID) || slices.Contains(got, all[1].ID) {
			t.Errorf("%s mounts %v", name, got)
		}
	}
	if err := o.RemoveAppSecret(ctx, all[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveAppSecret(ctx, all[0].ID); err != nil {
		t.Errorf("missing: %v", err)
	}
	// A secret without the annotation (made by hand) dates from its creation.
	if s := toSecret(corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "x", CreationTimestamp: metav1.NewTime(t0)}}); s.CreatedAt != t0 {
		t.Errorf("toSecret: %+v", s)
	}

	for _, tc := range []struct {
		name  string
		setup func(c *cluster)
	}{
		{"list", func(c *cluster) { c.fail("list", "secrets") }},
		{"get", func(c *cluster) { c.fail("get", "deployments") }},
		{"update", func(c *cluster) { c.fail("update", "deployments") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, o := newCluster(t)
			secrets(t, o, "shop")
			if err := o.UpsertCodebase(ctx, spec()); err != nil {
				t.Fatal(err)
			}
			tc.setup(c)
			wantErr(t, o.SyncAppSecrets(ctx, "shop"), "boom")
		})
	}
	c.fail("list", "secrets")
	if _, err := o.ListAppSecrets(ctx, ""); err == nil {
		t.Error("list: want error")
	}
}

func TestRun(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	secrets(t, o, "shop")
	if err := o.UpsertCodebase(ctx, spec()); err != nil {
		t.Fatal(err)
	}
	var created []string
	c.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		created = append(created, jobOf(a).Name)
		return false, nil, nil
	})
	var out bytes.Buffer
	exit, err := o.Run(ctx, "shop", []string{"drush", "cr"}, &out)
	if exit != 0 || err != nil || out.String() != "out\n" {
		t.Fatalf("Run = %d, %v, %q", exit, err, out.String())
	}
	if len(created) != 1 {
		t.Fatalf("jobs: %v", created)
	}
	pods, _ := c.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	p := pods.Items[0].Spec
	ct := p.Containers[0]
	if ct.Command[0] != "drush" || ct.ReadinessProbe != nil || *ct.SecurityContext.RunAsUser != webUID || p.RestartPolicy != corev1.RestartPolicyNever ||
		pods.Items[0].Labels["batch.kubernetes.io/job-name"] != created[0] {
		t.Errorf("job pod: %+v", p)
	}
	jobs, _ := c.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Error("job not removed")
	}

	// A failed command reports its exit code.
	c.pod = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 3},
	}}}}
	if exit, err := o.Run(ctx, "shop", []string{"drush"}, &out); exit != 3 || err != nil {
		t.Errorf("exit 3: %d %v", exit, err)
	}
	// A pod that failed for another reason is an error.
	c.pod = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "low on memory"}
	if _, err := o.Run(ctx, "shop", []string{"drush"}, &out); err == nil || err.Error() != "job pod failed: Evicted low on memory" {
		t.Errorf("evicted: %v", err)
	}
	// One that never starts says why.
	c.pod = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "not found"},
	}}}}
	fastPolls(t, 20*time.Millisecond)
	wantErr(t, run(o), "(ImagePullBackOff: not found)")
	c.pod = corev1.PodStatus{Phase: corev1.PodPending}
	wantErr(t, run(o), "(Pending)")
	// A running job runs until ctx ends.
	c.pod = corev1.PodStatus{Phase: corev1.PodRunning}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := o.Run(cctx, "shop", []string{"drush"}, &out); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("running: %v", err)
	}
}

func run(o *Orchestrator) error {
	_, err := o.Run(context.Background(), "shop", []string{"drush"}, &bytes.Buffer{})
	return err
}

func TestRunErrors(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, want string
		setup      func(c *cluster)
	}{
		{"codebase", "codebase shop", func(c *cluster) { c.AppsV1().Deployments(ns).Delete(ctx, "colony-cb-shop", metav1.DeleteOptions{}) }},
		{"create", "boom", func(c *cluster) { c.fail("create", "jobs") }},
		{"pods", "boom", func(c *cluster) { c.fail("list", "pods") }},
		{"pod", "boom", func(c *cluster) {
			c.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() == "" {
					return true, nil, errBoom
				}
				return false, nil, nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, o := newCluster(t)
			secrets(t, o, "shop")
			if err := o.UpsertCodebase(ctx, spec()); err != nil {
				t.Fatal(err)
			}
			tc.setup(c)
			wantErr(t, run(o), tc.want)
		})
	}
	// A log stream that fails loses the output, not the exit code.
	c, o := newCluster(t)
	secrets(t, o, "shop")
	o.UpsertCodebase(ctx, spec())
	c.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() == "log" {
			return true, nil, errBoom
		}
		return false, nil, nil
	})
	var out bytes.Buffer
	if exit, err := o.Run(ctx, "shop", []string{"drush"}, &out); exit != 0 || err != nil || out.Len() != 0 {
		t.Errorf("no logs: %d %v %q", exit, err, out.String())
	}
}

func TestDBJob(t *testing.T) {
	ctx := t.Context()
	c, o := newCluster(t)
	wantErr(t, dbJob(o), "secret colony_db_root does not exist")
	o.EnsureSecret(ctx, kernel.DBRootSecret, []byte("pw"))
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("CA"), 0o644)
	o.db.CAFile = ca
	var out bytes.Buffer
	if exit, err := o.DBJob(ctx, []string{"mariadb-dump"}, &out); exit != 0 || err != nil || out.String() != "out\n" {
		t.Fatalf("DBJob = %d %v %q", exit, err, out.String())
	}
	pods, _ := c.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	p := pods.Items[0].Spec
	ct := p.Containers[0]
	envs := map[string]string{}
	for _, e := range ct.Env {
		envs[e.Name] = e.Value
	}
	mounts := map[string]string{}
	for _, m := range ct.VolumeMounts {
		mounts[m.MountPath] = m.Name + ":" + m.SubPath
	}
	root := p.Volumes[1].Projected.Sources[0].Secret
	if ct.Image != "mariadb:11.8.10" || envs["COLONY_DB_USER"] != "admin" || mounts["/backups"] != "data:backups" ||
		mounts[kernel.CATarget] != "db-ca:data" || root.Name != "colony-db-root" || root.Items[0].Path != kernel.DBRootSecret {
		t.Errorf("db job: %+v %v %v", ct, envs, mounts)
	}

	// With tokens: a fresh token Secret per job, the old ones removed.
	o.dbPassword = func(context.Context) (string, error) { return "tok", nil }
	o.db.CAFile = ""
	for range 2 {
		if _, err := o.DBJob(ctx, []string{"psql"}, &out); err != nil {
			t.Fatal(err)
		}
	}
	toks, _ := c.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: labelKind + "=" + kindToken})
	if len(toks.Items) != 1 || string(toks.Items[0].Data[secretKey]) != "tok" {
		t.Errorf("tokens: %+v", toks.Items)
	}
	o.dbPassword = func(context.Context) (string, error) { return "", errBoom }
	wantErr(t, dbJob(o), "boom")
	o.dbPassword = func(context.Context) (string, error) { return "tok", nil }
	o.db.CAFile = "/nonexistent"
	wantErr(t, dbJob(o), "no such file")
	c.fail("list", "secrets")
	wantErr(t, dbJob(o), "boom")
}

func dbJob(o *Orchestrator) error {
	_, err := o.DBJob(context.Background(), []string{"x"}, &bytes.Buffer{})
	return err
}

func TestRolledOut(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Generation: 2}, Status: appsv1.DeploymentStatus{
		ObservedGeneration: 1,
		Conditions:         []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse}},
	}}
	if done, err := rolledOut(d); done || err != nil {
		t.Errorf("an earlier template's conditions: %v %v", done, err)
	}
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 1, Replicas: 2, AvailableReplicas: 1}
	if done, _ := rolledOut(d); done {
		t.Error("an old pod is still there")
	}
	d.Status.Replicas = 1
	if done, _ := rolledOut(d); !done {
		t.Error("one replica by default")
	}
}

func TestPollTimesOut(t *testing.T) {
	fastPolls(t, 10*time.Millisecond)
	wantErr(t, poll(t.Context(), "x", func() (bool, error) { return false, nil }), "waiting for x: context deadline exceeded")
}

// The cluster interface the tests use is the clientset's.
var _ kubernetes.Interface = (*cluster)(nil)

func TestSmallParts(t *testing.T) {
	if ok, why := started(nil); ok || why != "no pod yet" {
		t.Errorf("started(nil) = %v %q", ok, why)
	}
	if rt := runtimeOf(map[string]string{labelRuntime: "rails"}); rt.Name != kernel.RuntimeDrupal {
		t.Errorf("unknown runtime: %s", rt.Name)
	}
}
