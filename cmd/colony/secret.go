package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/bilaldmr/colony/internal/secret"
	"github.com/spf13/cobra"
)

// scopeFlags adds --site and --codebase; exactly one is required.
func scopeFlags(cmd *cobra.Command, sc *secret.Scope) {
	cmd.Flags().StringVar(&sc.Site, "site", "", "the secret belongs to this site")
	cmd.Flags().StringVar(&sc.Codebase, "codebase", "", "the secret belongs to every site of this codebase")
	cmd.MarkFlagsOneRequired("site", "codebase")
	cmd.MarkFlagsMutuallyExclusive("site", "codebase")
}

func newSecretCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "secret", Short: "Manage application secrets (third-party credentials); values are never shown"}

	var setScope secret.Scope
	set := &cobra.Command{
		Use:   "set NAME (--site SITE | --codebase CODEBASE) < value",
		Short: "Set or rotate a secret; the value is read from stdin, never from the command line",
		Long: "Stores the value as a Swarm secret, mounts it into the codebase's containers\n" +
			"(Drupal reads it with colony_app_secret('NAME')) and removes the previous version.\n" +
			"  printf '%s' \"$KEY\" | colony secret set STRIPE_KEY --site shop",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := cmd.InOrStdin()
			if f, ok := in.(*os.File); ok {
				if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
					io.WriteString(cmd.ErrOrStderr(), "reading the value from stdin; end with Ctrl-D\n")
				}
			}
			v, err := io.ReadAll(io.LimitReader(in, 500<<10+1))
			if err != nil {
				return err
			}
			if len(v) > 500<<10 {
				return errors.New("the value is larger than 500 KiB (the Swarm secret limit)")
			}
			v = bytes.TrimSuffix(bytes.TrimSuffix(v, []byte("\n")), []byte("\r"))
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.secrets.Set(cmd.Context(), setScope, args[0], v); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "secret "+args[0]+" set\n")
			return nil
		},
	}
	scopeFlags(set, &setScope)

	var rmScope secret.Scope
	rm := &cobra.Command{
		Use: "rm NAME (--site SITE | --codebase CODEBASE)", Short: "Remove a secret (every version)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.secrets.Remove(cmd.Context(), rmScope, args[0]); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "secret "+args[0]+" removed\n")
			return nil
		},
	}
	scopeFlags(rm, &rmScope)

	var cb string
	list := &cobra.Command{
		Use: "list [--codebase CODEBASE]", Short: "List secrets with where they belong and when they were last set", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			xs, err := a.secrets.List(cmd.Context(), cb)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			io.WriteString(w, "CODEBASE\tSITE\tNAME\tSET\n")
			for _, x := range xs {
				site := x.Site
				if site == "" {
					site = "(all)"
				}
				io.WriteString(w, x.Codebase+"\t"+site+"\t"+x.Name+"\t"+x.CreatedAt.UTC().Format(time.DateTime)+"\n")
			}
			return w.Flush()
		},
	}
	list.Flags().StringVar(&cb, "codebase", "", "only this codebase")

	cmd.AddCommand(set, rm, list)
	return cmd
}
