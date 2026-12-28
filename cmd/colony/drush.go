package main

import (
	"github.com/spf13/cobra"
)

// newCLICmd is colony drush, colony wp or colony app (.NET's colony-app):
// the CLI of a site of a codebase with that runtime (kernel.Runtime.CLI).
func newCLICmd(cli, tool string) *cobra.Command {
	return &cobra.Command{
		Use: cli + " SITE -- ARGS...", Short: "Run " + tool + " for a site; exits with " + tool + "'s exit code", Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			exit, err := a.sites.Exec(cmd.Context(), args[0], cli, args[1:], cmd.OutOrStdout())
			done()
			if err != nil {
				return err
			}
			if exit != 0 {
				return exitCode(exit)
			}
			return nil
		},
	}
}
