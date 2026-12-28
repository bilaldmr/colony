package main

import (
	"io"
	"strconv"

	"github.com/bilaldmr/colony/internal/deploy"
	"github.com/spf13/cobra"
)

func newDeployCmd() *cobra.Command {
	var o deploy.Opts
	cmd := &cobra.Command{
		Use: "deploy CODEBASE --image IMG", Short: "Roll a codebase to a new image and update its sites (drush deploy, wp core update-db)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			res, err := a.deploys.Deploy(cmd.Context(), args[0], o, cmd.OutOrStdout())
			if len(res.Deployed)+len(res.Failed) > 0 {
				io.WriteString(cmd.ErrOrStderr(), "deployed: "+strconv.Itoa(len(res.Deployed))+", failed: "+strconv.Itoa(len(res.Failed))+"\n")
			}
			return err
		},
	}
	cmd.Flags().StringVar(&o.Image, "image", "", "new image (required)")
	cmd.Flags().IntVar(&o.Batch, "batch", 4, "sites deployed concurrently")
	cmd.Flags().BoolVar(&o.Maintenance, "maintenance", false, "enable maintenance mode around each site's deploy (drupal)")
	cmd.Flags().BoolVar(&o.SkipConfig, "skip-config", false, "drupal: run drush updatedb and cache:rebuild instead of drush deploy (for images without committed config)")
	_ = cmd.MarkFlagRequired("image")
	return cmd
}
