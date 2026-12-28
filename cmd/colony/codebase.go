package main

import (
	"io"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func newCodebaseCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "codebase", Short: "Manage codebases (one Drupal, WordPress or .NET image each)"}

	var image, docroot, runtime string
	var port int
	var cron time.Duration
	add := &cobra.Command{
		Use: "add NAME", Short: "Add a codebase, or update its image, port and docroot", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.codebases.Add(cmd.Context(), args[0], runtime, image, port, docroot, cron); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "codebase "+args[0]+" running "+image+"\n")
			return nil
		},
	}
	add.Flags().StringVar(&image, "image", "", "application image (required)")
	add.Flags().StringVar(&runtime, "runtime", "", "drupal (default), wordpress or dotnet; fixed after the first add")
	add.Flags().IntVar(&port, "port", 0, "HTTP port inside the container (default: 80, dotnet 8080)")
	add.Flags().StringVar(&docroot, "docroot", "", "docroot inside the container (default: /var/www/html/web for drupal, /var/www/html for wordpress, /app/wwwroot for dotnet)")
	add.Flags().DurationVar(&cron, "cron-interval", 15*time.Minute, "interval between cron runs")
	_ = add.MarkFlagRequired("image")

	list := &cobra.Command{
		Use: "list", Short: "List codebases", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			cbs, err := a.codebases.List(cmd.Context())
			if err != nil {
				return err
			}
			sites, err := a.sites.List(cmd.Context())
			if err != nil {
				return err
			}
			n := map[string]int{}
			for _, s := range sites {
				n[s.Codebase]++
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			io.WriteString(w, "NAME\tRUNTIME\tIMAGE\tPORT\tDOCROOT\tSITES\n")
			for _, cb := range cbs {
				io.WriteString(w, cb.Name+"\t"+cb.Runtime+"\t"+cb.Image+"\t"+strconv.Itoa(cb.Port)+"\t"+cb.Docroot+"\t"+strconv.Itoa(n[cb.Name])+"\n")
			}
			return w.Flush()
		},
	}

	remove := &cobra.Command{
		Use: "remove NAME", Short: "Remove a codebase without sites", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, done, err := openApp()
			if err != nil {
				return err
			}
			defer done()
			if err := a.codebases.Remove(cmd.Context(), args[0]); err != nil {
				return err
			}
			io.WriteString(cmd.OutOrStdout(), "codebase "+args[0]+" removed\n")
			return nil
		},
	}

	cmd.AddCommand(add, list, remove)
	return cmd
}
