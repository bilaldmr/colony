package main

import (
	"errors"
	"io"
	"strconv"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
	"github.com/spf13/cobra"
)

func newBackupCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use: "backup SITE | --all", Short: "Archive a site's database and files; prints the archive path",
		Args: func(_ *cobra.Command, args []string) error {
			if all != (len(args) == 0) || len(args) > 1 {
				return errors.New("give one site or --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if !all {
				path, err := a.backups.Backup(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				_, err = io.WriteString(cmd.OutOrStdout(), path+"\n")
				return err
			}
			return backupAll(cmd, a)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "archive every active site; one failure does not stop the others (for a timer)")
	return cmd
}

// backupAll archives every active site, reporting each, and fails if any did.
func backupAll(cmd *cobra.Command, a app) error {
	sites, err := a.sites.List(cmd.Context())
	if err != nil {
		return err
	}
	failed := 0
	for _, s := range sites {
		if s.Status != kernel.StatusActive {
			continue
		}
		path, err := a.backups.Backup(cmd.Context(), s.Name)
		if errors.Is(err, errs.ErrNotFound) {
			continue // deleted since the list
		}
		if err != nil {
			failed++
			io.WriteString(cmd.ErrOrStderr(), s.Name+": "+err.Error()+"\n")
			continue
		}
		io.WriteString(cmd.OutOrStdout(), s.Name+": "+path+"\n")
	}
	if failed > 0 {
		return errors.New(strconv.Itoa(failed) + " backups failed")
	}
	return nil
}

func newRestoreCmd() *cobra.Command {
	var as, identity string
	cmd := &cobra.Command{
		Use: "restore SITE FILE [--as NEW]", Short: "Restore a site from a backup archive, re-creating it if needed", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.backups.Restore(cmd.Context(), args[0], absPath(cmd, args[1]), as, absPath(cmd, identity)); err != nil {
				return err
			}
			name := args[0]
			if as != "" {
				name = as
			}
			_, err = io.WriteString(cmd.OutOrStdout(), "site "+name+" restored from "+args[1]+"\n")
			return err
		},
	}
	cmd.Flags().StringVar(&identity, "identity", "", "age identity file that opens an encrypted archive (bring it for the restore; do not keep it on the host)")
	cmd.Flags().StringVar(&as, "as", "", "restore as a new site with this name (only its primary domain)")
	return cmd
}
