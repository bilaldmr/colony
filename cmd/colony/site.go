package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/site"
	"github.com/spf13/cobra"
)

func newSiteCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "site", Short: "Manage sites"}

	var opts site.CreateOpts
	create := &cobra.Command{
		Use: "create NAME", Short: "Create a site (re-run to finish an interrupted one)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			s, err := a.sites.Create(cmd.Context(), args[0], opts, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "site "+s.Name+" is ready: "+s.URL+"\nadmin / "+s.AdminPassword+"\n")
			return nil
		},
	}
	create.Flags().StringVar(&opts.Codebase, "codebase", "default", "codebase to run the site in")
	create.Flags().StringVar(&opts.Profile, "profile", "standard", "Drupal install profile")
	create.Flags().BoolVar(&opts.ExistingConfig, "existing-config", false, "install from existing configuration")

	list := &cobra.Command{
		Use: "list", Short: "List sites", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			sites, err := a.sites.List(cmd.Context())
			if err != nil {
				return err
			}
			doms, err := a.sites.Domains(cmd.Context(), "")
			if err != nil {
				return err
			}
			primary := map[string]string{}
			for _, d := range doms {
				if d.Primary {
					primary[d.Site] = d.Host
				}
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			io.WriteString(w, "NAME\tCODEBASE\tSTATUS\tPRIMARY DOMAIN\n")
			for _, s := range sites {
				io.WriteString(w, s.Name+"\t"+s.Codebase+"\t"+s.Status+"\t"+primary[s.Name]+"\n")
			}
			return w.Flush()
		},
	}

	info := &cobra.Command{
		Use: "info NAME", Short: "Show a site", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			s, doms, err := a.sites.Info(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			var b strings.Builder
			b.WriteString("name:      " + s.Name + "\ncodebase:  " + s.Codebase + "\nstatus:    " + s.Status +
				"\ndatabase:  " + kernel.SiteDB(s.Name) + "\ncreated:   " + s.CreatedAt.Format("2006-01-02 15:04:05") + "\ndomains:\n")
			for _, d := range doms {
				b.WriteString("  " + d.Host)
				if d.Primary {
					b.WriteString(" (primary)")
				}
				b.WriteString("\n")
			}
			_, err = io.WriteString(cmd.OutOrStdout(), b.String())
			return err
		},
	}

	var yes, noBackup bool
	del := &cobra.Command{
		Use: "delete NAME", Short: "Delete a site (backs up first unless --no-backup)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				io.WriteString(cmd.ErrOrStderr(), "This deletes site "+args[0]+", its database and files. Type the name to confirm: ")
				line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if strings.TrimRight(line, "\r\n") != args[0] {
					return errors.New("aborted: name did not match")
				}
			}
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			path, err := a.sites.Delete(cmd.Context(), args[0], !noBackup)
			if err != nil {
				return err
			}
			if path != "" {
				io.WriteString(cmd.OutOrStdout(), "backup: "+path+"\n")
			}
			io.WriteString(cmd.OutOrStdout(), "site "+args[0]+" deleted\n")
			return nil
		},
	}
	del.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	del.Flags().BoolVar(&noBackup, "no-backup", false, "skip the backup before deleting")

	var into string
	cp := &cobra.Command{
		Use: "copy SOURCE TARGET [--codebase CODEBASE]", Short: "Copy a site's database and files to another site, new or live (backed up first)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.backups.Copy(cmd.Context(), args[0], args[1], into); err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), "site "+args[0]+" copied to "+args[1]+"\n")
			return err
		},
	}
	cp.Flags().StringVar(&into, "codebase", "", "codebase of the target (a staging codebase); default: the target's, else the source's")
	cmd.AddCommand(create, list, info, del, cp)
	return cmd
}
