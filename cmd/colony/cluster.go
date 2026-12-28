package main

import (
	"context"
	"errors"
	"io"

	"github.com/spf13/cobra"

	"github.com/bilaldmr/colony/internal/adapters/agecrypt"
	"github.com/bilaldmr/colony/internal/kernel"
)

func newClusterInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cluster-init",
		Short: "Set up the data volume and the registry on Kubernetes (the Helm chart's install job); safe to re-run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runClusterInit(cmd.Context(), cmd.OutOrStdout())
		},
	}
}

// runClusterInit is init on Kubernetes. The chart wrote the config, the
// admin password (db_root, or none with tokens) and the colony_db_root
// Secret, and runs Traefik; this makes the volume's layout, the registry
// and its read-only user, and colony.yml.
func runClusterInit(ctx context.Context, out io.Writer) (err error) {
	cfg, err := kernel.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	switch {
	case cfg.Kubernetes == (kernel.Kubernetes{}):
		return errors.New(cfgPath + " has no kubernetes section: on a host, run colony init")
	case !cfg.Database().External():
		return errors.New(cfgPath + ": set db_external; on Kubernetes colony uses a managed database")
	}
	if err := agecrypt.Check(cfg.BackupRecipients); err != nil {
		return err
	}
	if err := checkDBExternal(cfg.DBExternal, cfg.DB); err != nil {
		return err
	}
	if _, err := kernel.ParseProxies(cfg.TrustedProxies); err != nil {
		return err
	}
	if err := dataDirs(cfg.DataDir, -1); err != nil {
		return err
	}
	orch, err := newKube(cfg)
	if err != nil {
		return err
	}
	roPW := kernel.RandomHex(32)
	created, err := orch.EnsureSecret(ctx, registryRO, []byte(roPW))
	if err != nil {
		return err
	}
	defer func() {
		if err != nil && created { // the next run could not read it back
			_ = orch.RemoveSecret(context.WithoutCancel(ctx), registryRO)
		}
	}()
	reg, err := openStoreFn(cfg)
	if err != nil {
		return err
	}
	defer reg.Close()
	io.WriteString(out, "waiting for the database...\n")
	if err = prepareRegistry(ctx, reg, cfg, created, roPW); err != nil {
		return err
	}
	a, err := wire(cfg, reg, orch)
	if err != nil {
		return err
	}
	if err = a.routes.Sync(ctx); err != nil {
		return err
	}
	io.WriteString(out, "colony is ready. Point a wildcard DNS record *."+cfg.BaseDomain+" at the Traefik service, then run colony codebase add in the colony pod.\n")
	return nil
}
