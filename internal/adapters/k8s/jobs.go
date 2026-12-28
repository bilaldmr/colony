package k8s

import (
	"context"
	"errors"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Run runs cmd (drush ..., wp ...) as a Job from colony-cb-<codebase>'s pod
// template, as kernel.WebUser.
func (o *Orchestrator) Run(ctx context.Context, codebase string, cmd []string, out io.Writer) (int, error) {
	d, err := o.cli.AppsV1().Deployments(o.ns).Get(ctx, webName(codebase), metav1.GetOptions{})
	if err != nil {
		return 0, errs.Wrap("codebase "+codebase, err)
	}
	return o.runJob(ctx, cliTemplate(d.Spec.Template, cmd), out)
}

// DBJob runs cmd in the database's client image (kernel.Database.Image).
func (o *Orchestrator) DBJob(ctx context.Context, cmd []string, out io.Writer) (int, error) {
	root, err := o.dbRoot(ctx)
	if err != nil {
		return 0, err
	}
	ca, err := o.caConfig(ctx)
	if err != nil {
		return 0, err
	}
	return o.runJob(ctx, dbTemplate(o.db, root, ca, o.claim, cmd), out)
}

// dbRoot is the Secret with the admin's password for a DB job:
// colony-db-root, or a fresh token Secret. Token Secrets of earlier jobs
// are removed first.
// ponytail: the last job's token Secret stays until the next DB job; it has
// expired by then (RDS tokens live 15 minutes).
func (o *Orchestrator) dbRoot(ctx context.Context) (string, error) {
	if o.dbPassword == nil {
		return objName(kernel.DBRootSecret), o.secret(ctx, kernel.DBRootSecret)
	}
	sc := o.cli.CoreV1().Secrets(o.ns)
	old, err := sc.List(ctx, metav1.ListOptions{LabelSelector: labelKind + "=" + kindToken})
	if err != nil {
		return "", err
	}
	for _, x := range old.Items {
		_ = sc.Delete(ctx, x.Name, metav1.DeleteOptions{}) // gone already, or next time
	}
	tok, err := o.dbPassword(ctx)
	if err != nil {
		return "", err
	}
	name := "colony-db-token-" + kernel.RandomHex(8)
	_, err = sc.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{labelKind: kindToken}},
		Data:       map[string][]byte{secretKey: []byte(tok)},
	}, metav1.CreateOptions{})
	return name, err
}

// jobPod is the pod of job name, nil while there is none.
func (o *Orchestrator) jobPod(ctx context.Context, name string) (*corev1.Pod, error) {
	res, err := o.cli.CoreV1().Pods(o.ns).List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + name})
	if err != nil || len(res.Items) == 0 {
		return nil, err
	}
	return &res.Items[0], nil
}

// started reports a pod that ran or runs; why it waits otherwise.
func started(p *corev1.Pod) (bool, string) {
	if p == nil {
		return false, "no pod yet"
	}
	if p.Status.Phase != corev1.PodPending {
		return true, ""
	}
	for _, c := range p.Status.ContainerStatuses {
		if w := c.State.Waiting; w != nil {
			return false, w.Reason + ": " + w.Message
		}
	}
	return false, string(p.Status.Phase)
}

// result is the exit of a finished pod: Succeeded, or Failed with the
// container's non-zero exit code; any other end is an error.
func result(p *corev1.Pod) (done bool, exit int, err error) {
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		return true, 0, nil
	case corev1.PodFailed:
		for _, c := range p.Status.ContainerStatuses {
			if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
				return true, int(t.ExitCode), nil
			}
		}
		return true, 0, errors.New("job pod failed: " + p.Status.Reason + " " + p.Status.Message)
	}
	return false, 0, nil
}

// runJob creates the Job, waits for its pod to start, streams its logs into
// out, waits for it to end and removes the Job.
func (o *Orchestrator) runJob(ctx context.Context, template corev1.PodTemplateSpec, out io.Writer) (int, error) {
	j := job(template)
	jobs := o.cli.BatchV1().Jobs(o.ns)
	if _, err := jobs.Create(ctx, j, metav1.CreateOptions{}); err != nil {
		return 0, err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		// a leftover Job is harmless: it goes an hour after it ends
		_ = jobs.Delete(rctx, j.Name, metav1.DeleteOptions{PropagationPolicy: new(metav1.DeletePropagationBackground)})
	}()
	var pod *corev1.Pod
	why := ""
	err := poll(ctx, "job "+j.Name+" to start", func() (bool, error) {
		var err error
		if pod, err = o.jobPod(ctx, j.Name); err != nil {
			return false, err
		}
		var ok bool
		ok, why = started(pod)
		return ok, nil
	})
	if err != nil {
		return 0, errors.New(err.Error() + " (" + why + ")")
	}
	// ponytail: a log stream error is dropped; the exit code is still reported.
	if rc, err := o.cli.CoreV1().Pods(o.ns).GetLogs(pod.Name, &corev1.PodLogOptions{Follow: true}).Stream(ctx); err == nil {
		_, _ = io.Copy(out, rc)
		rc.Close()
	}
	// The stream ends with the container; a running job runs until ctx ends.
	for {
		p, err := o.cli.CoreV1().Pods(o.ns).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return 0, err
		}
		if done, exit, err := result(p); done {
			return exit, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
