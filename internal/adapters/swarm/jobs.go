package swarm

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// jobResult reports whether a job task is finished and its exit code. Only
// Complete, or Failed with a non-zero container exit code, is a normal exit;
// every other terminal state is an error.
func jobResult(t swarmtypes.Task) (done bool, exit int, err error) {
	st := t.Status
	switch st.State {
	case swarmtypes.TaskStateComplete, swarmtypes.TaskStateFailed, swarmtypes.TaskStateRejected,
		swarmtypes.TaskStateShutdown, swarmtypes.TaskStateOrphaned, swarmtypes.TaskStateRemove:
	default:
		return false, 0, nil
	}
	cs := st.ContainerStatus
	hasExit := cs != nil && cs.ContainerID != ""
	switch {
	case st.State == swarmtypes.TaskStateComplete && hasExit:
		return true, cs.ExitCode, nil
	case st.State == swarmtypes.TaskStateFailed && hasExit && cs.ExitCode != 0:
		return true, cs.ExitCode, nil
	}
	msg := st.Err
	if msg == "" {
		msg = st.Message
	}
	return true, 0, errors.New("job task " + string(st.State) + ": " + msg)
}

// waitJob polls tasks until a job task is terminal. Only the wait for the
// task to start is bounded by waitTimeout; a running job runs until ctx ends.
func waitJob(ctx context.Context, tasks func() ([]swarmtypes.Task, error)) (int, error) {
	deadline := time.Now().Add(waitTimeout)
	started := false
	for {
		ts, err := tasks()
		if err != nil {
			return 0, err
		}
		for _, t := range ts {
			if done, exit, err := jobResult(t); done {
				return exit, err
			}
			started = started || t.Status.State == swarmtypes.TaskStateRunning
		}
		if !started && time.Now().After(deadline) {
			return 0, errors.New("job did not start within " + waitTimeout.String())
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// Run runs cmd (drush ..., wp ...) as a job built from colony-cb-<codebase>.
func (o *Orchestrator) Run(ctx context.Context, codebase string, cmd []string, out io.Writer) (int, error) {
	svc, err := o.inspect(ctx, webName(codebase))
	if err != nil {
		return 0, errs.Wrap("codebase "+codebase, err)
	}
	return o.runJob(ctx, cliJobSpec(svc.Spec, cmd), out)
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
	return o.runJob(ctx, dbJobSpec(o.db, DBRefs{Root: root, CA: ca}, o.dataDir, cmd), out)
}

// Token secrets of DB jobs: colony_db_token_<random>, labelled.
const (
	tokenPrefix = "colony_db_token_"
	kindToken   = "db-token"
)

// dbRoot is the secret with the admin's password for a DB job: colony_db_root,
// or a fresh token secret. Token secrets of earlier jobs are removed first.
// ponytail: the last job's token secret stays until the next DB job; it has
// expired by then (RDS tokens live 15 minutes).
func (o *Orchestrator) dbRoot(ctx context.Context) (Ref, error) {
	if o.dbPassword == nil {
		return o.secret(ctx, kernel.DBRootSecret)
	}
	old, err := o.cli.SecretList(ctx, client.SecretListOptions{Filters: client.Filters{}.Add("label", labelKind+"="+kindToken)})
	if err != nil {
		return Ref{}, err
	}
	for _, s := range old.Items {
		_, _ = o.cli.SecretRemove(ctx, s.ID, client.SecretRemoveOptions{}) // in use by a running job: next time
	}
	tok, err := o.dbPassword(ctx)
	if err != nil {
		return Ref{}, err
	}
	name := tokenPrefix + kernel.RandomHex(8)
	res, err := o.cli.SecretCreate(ctx, client.SecretCreateOptions{Spec: swarmtypes.SecretSpec{
		Annotations: swarmtypes.Annotations{Name: name, Labels: map[string]string{labelKind: kindToken}}, Data: []byte(tok),
	}})
	return Ref{ID: res.ID, Name: name}, err
}

// runJob creates the job service, streams its logs into out, waits for its
// task to finish and removes the service.
func (o *Orchestrator) runJob(ctx context.Context, spec swarmtypes.ServiceSpec, out io.Writer) (int, error) {
	id, err := o.create(ctx, spec, false)
	if err != nil {
		return 0, err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = o.cli.ServiceRemove(rctx, id, client.ServiceRemoveOptions{}) // a leftover job is harmless
	}()

	logCtx, stopLogs := context.WithCancel(ctx)
	defer stopLogs()
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		rc, err := o.cli.ServiceLogs(logCtx, id, client.ServiceLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
		if err != nil {
			return
		}
		defer rc.Close()
		_, _ = stdcopy.StdCopy(out, out, rc)
	}()
	// ponytail: a log stream error is dropped; the exit code is still reported.

	exit, err := waitJob(ctx, func() ([]swarmtypes.Task, error) {
		res, err := o.cli.TaskList(ctx, client.TaskListOptions{Filters: client.Filters{}.Add("service", id)})
		return res.Items, err
	})
	if err == nil {
		// Let the tail of the logs arrive before cutting the stream.
		select {
		case <-logsDone:
		case <-time.After(logTail):
		}
	}
	stopLogs()
	<-logsDone
	return exit, err
}
