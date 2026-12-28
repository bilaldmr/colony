package main

import (
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func newDomainCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "domain", Short: "Manage site domains"}

	add := &cobra.Command{
		Use: "add SITE HOST", Short: "Add a domain to a site", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.sites.AddDomain(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "domain "+args[1]+" added to "+args[0]+"\n")
			return nil
		},
	}
	remove := &cobra.Command{
		Use: "remove HOST", Short: "Remove a non-primary domain", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.sites.RemoveDomain(cmd.Context(), args[0]); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "domain "+args[0]+" removed\n")
			return nil
		},
	}
	move := &cobra.Command{
		Use: "move HOST SITE", Short: "Point a non-primary domain at another site (blue/green switch to a clone)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.sites.MoveDomain(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "domain "+args[0]+" now serves "+args[1]+"\n")
			return nil
		},
	}
	list := &cobra.Command{
		Use: "list [SITE]", Short: "List domains", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			site := ""
			if len(args) == 1 {
				site = args[0]
			}
			doms, err := a.sites.Domains(cmd.Context(), site)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			io.WriteString(w, "HOST\tSITE\tPRIMARY\n")
			for _, d := range doms {
				io.WriteString(w, d.Host+"\t"+d.Site+"\t"+strconv.FormatBool(d.Primary)+"\n")
			}
			return w.Flush()
		},
	}
	cmd.AddCommand(add, remove, move, list)
	return cmd
}
