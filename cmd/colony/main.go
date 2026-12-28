package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/spf13/cobra"
)

var version = "dev"

// cfgPath is the --config flag (local runs only; the agent uses its own).
var cfgPath = kernel.DefaultConfigPath

func main() {
	if v := os.Getenv("COLONY_CONFIG"); v != "" {
		cfgPath = v
	}
	// Ctrl-C cancels cmd.Context(); cleanups that use context.WithoutCancel still run.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var code int
	args := os.Args[1:]
	switch {
	case geteuid() != 0 && len(args) > 0 && (args[0] == "init" || args[0] == "agent"):
		io.WriteString(os.Stderr, "Error: colony "+args[0]+" must run as root\n")
		code = 1
	case geteuid() != 0 && (len(args) == 0 || args[0] == "help" || args[0] == "version" || args[0] == "-h" || args[0] == "--help"):
		code = execute(ctx, newRootCmd(false), os.Stderr) // needs nothing the agent has
	case geteuid() != 0:
		// Non-root users go through colony-agent, which checks their role.
		code = forward(ctx, args)
	default:
		start := time.Now()
		root := newRootCmd(true)
		code = execute(ctx, root, os.Stderr)
		if len(os.Args) > 1 && os.Args[1] != "agent" { // the agent audits each request itself
			name := os.Getenv("SUDO_USER")
			uid, _ := strconv.Atoi(os.Getenv("SUDO_UID"))
			if name == "" {
				name = "root"
			}
			audit(auditEntry{
				Time: start.UTC(), User: name, UID: uid, Via: "local", Args: os.Args[1:], Exit: code,
				Duration: time.Since(start).Round(time.Millisecond).String(),
			})
		}
	}
	stop()
	exit(code)
}

// newRootCmd builds the command tree. local adds what only root on the host
// may run (init, cluster-init, agent) and the --config flag; the agent serves the rest.
func newRootCmd(local bool) *cobra.Command {
	root := &cobra.Command{Use: "colony", Short: "Drupal, WordPress and .NET multisite on Docker Swarm or Kubernetes", SilenceUsage: true, SilenceErrors: true}
	if local {
		root.PersistentFlags().StringVar(&cfgPath, "config", cfgPath, "config file path (env COLONY_CONFIG)")
		root.AddCommand(newInitCmd(), newClusterInitCmd(), newAgentCmd())
	}
	root.AddCommand(&cobra.Command{
		Use: "version", Short: "Print the version",
		Run: func(cmd *cobra.Command, _ []string) { io.WriteString(cmd.OutOrStdout(), version+"\n") },
	})
	root.AddCommand(newCodebaseCmd(), newSiteCmd(), newDomainCmd(), newDeployCmd(), newCLICmd("drush", "drush"), newCLICmd("wp", "wp"), newCLICmd("app", "colony-app"),
		newBackupCmd(), newRestoreCmd(), newSecretCmd())
	return root
}

// exitCode is an error that sets the exit code without a message (drush's own).
type exitCode int

func (e exitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }

// execute runs root and returns the process exit code, printing the error.
func execute(ctx context.Context, root *cobra.Command, stderr io.Writer) int {
	err := root.ExecuteContext(ctx)
	var ec exitCode
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ec):
		return int(ec)
	}
	io.WriteString(stderr, "Error: "+err.Error()+"\n")
	return 1
}
