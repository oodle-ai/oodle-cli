package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/config"
	"github.com/oodle-ai/oodle-cli/internal/output"
	"github.com/oodle-ai/oodle-cli/internal/skills"
)

// Persistent flag values; populated by cobra during parsing.
type rootFlags struct {
	apiKey   string
	instance string
	apiURL   string
	output   string
	retries  int
	force    bool
}

// commandsSkippingConfig are commands that must run without a fully-resolved
// config (since they may exist precisely to *create* one or have no need for
// API access).
var commandsSkippingConfig = map[string]bool{
	"configure":  true,
	"auth":       true,
	"version":    true,
	"help":       true,
	"completion": true,
	"skills":     true,
	"mcp":        true,
}

// NewRootCmd builds the root cobra command tree.
func NewRootCmd() *cobra.Command {
	flags := &rootFlags{}

	root := &cobra.Command{
		Use:   "oodle",
		Short: "Oodle CLI – manage your Oodle observability platform",
		Long: `oodle is the command-line interface for the Oodle observability platform.

Configure credentials with 'oodle configure' or via the OODLE_API_KEY,
OODLE_INSTANCE, and OODLE_DEPLOYMENT environment variables.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		// Show help when invoked without a subcommand or with an unknown one.
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			api.SetClientInfo(clientInfoFor(cmd))
			if shouldSkipConfig(cmd) {
				// Even commands that skip config benefit from output format
				// detection (e.g. version with -o json).
				ctx := withOutput(cmd.Context(), output.DetectFormat(flags.output))
				cmd.SetContext(ctx)
				return nil
			}
			cfg, err := config.LoadConfig(flags.apiKey, flags.instance, flags.apiURL)
			if err != nil {
				return err
			}
			c, err := api.NewClient(cfg, flags.retries)
			if err != nil {
				return fmt.Errorf("creating API client: %w", err)
			}
			ctx := cmd.Context()
			ctx = withClient(ctx, c)
			ctx = withOutput(ctx, output.DetectFormat(flags.output))
			ctx = withInstance(ctx, cfg.Instance)
			cmd.SetContext(ctx)
			return nil
		},
	}

	pf := root.PersistentFlags()
	pf.StringVar(&flags.apiKey, "api-key", "", "Oodle API key (overrides OODLE_API_KEY)")
	pf.StringVar(&flags.instance, "instance", "", "Oodle instance ID (overrides OODLE_INSTANCE)")
	pf.StringVar(&flags.apiURL, "api-url", "", "Oodle API URL (overrides OODLE_DEPLOYMENT/OODLE_API_URL)")
	pf.StringVarP(&flags.output, "output", "o", "", "Output format: table, json, yaml, csv, graph, stats (auto-detected from TTY)")
	pf.IntVar(&flags.retries, "retries", 3, "Number of retries for transient API failures")
	pf.BoolVar(&flags.force, "force", false, "Skip confirmation prompts for destructive actions")

	root.AddCommand(newConfigureCmd(flags))
	root.AddCommand(newAuthCmd(flags))
	root.AddCommand(newVersionCmd())
	root.AddCommand(newMonitorsCmd())
	root.AddCommand(newNotifiersCmd())
	root.AddCommand(newNotificationPoliciesCmd())
	root.AddCommand(newMutingRulesCmd())
	root.AddCommand(newLogMetricsCmd())
	root.AddCommand(newSyntheticMonitorsCmd())
	root.AddCommand(newDashboardsCmd())
	root.AddCommand(newFoldersCmd())
	root.AddCommand(newDropRulesCmd())
	root.AddCommand(newRecordingRulesCmd())
	root.AddCommand(newVirtualMetricsCmd())
	root.AddCommand(newSLOsCmd())
	root.AddCommand(newSIEMCmd())
	root.AddCommand(newMetricsCmd())
	root.AddCommand(newTracesCmd())
	root.AddCommand(newGenAICmd())
	root.AddCommand(newApiKeysCmd())
	root.AddCommand(newUsersCmd())
	root.AddCommand(newLogsCmd())
	root.AddCommand(newIntegrationsCmd())
	root.AddCommand(newGrafanaCmd())
	root.AddCommand(newNewRelicCmd())
	root.AddCommand(newSkillsCmd())
	root.AddCommand(newSetupCmd(flags))
	root.AddCommand(newMcpCmd())

	return root
}

// skipConfigAnnotation is the cobra annotation key that marks a command as not
// requiring a fully-resolved config. Commands that carry this annotation with
// value "true" bypass the normal config/auth loading in PersistentPreRunE.
const skipConfigAnnotation = "skipConfig"

// shouldSkipConfig returns true if the command (or any ancestor) is in the
// skip list, carries the skipConfig annotation, or IS the root (invoked bare,
// e.g. just "oodle" with no subcommand — its RunE shows help and needs no
// credentials).
func shouldSkipConfig(cmd *cobra.Command) bool {
	if cmd.Parent() == nil {
		// Root command itself: bare "oodle" shows help, no API needed.
		return true
	}
	// Check annotations on the command itself (not ancestors — the
	// annotation is opt-in per leaf command).
	if cmd.Annotations[skipConfigAnnotation] == "true" {
		return true
	}
	for c := cmd; c != nil; c = c.Parent() {
		if commandsSkippingConfig[c.Name()] {
			return true
		}
	}
	return false
}

// forceFlag walks up the command tree to find the persistent --force flag
// value. Sub-commands can use this to honor --force without re-declaring it.
func forceFlag(cmd *cobra.Command) bool {
	v, err := cmd.Flags().GetBool("force")
	if err != nil {
		return false
	}
	return v
}

// Execute is the package entry point invoked by main.
func Execute() {
	root := NewRootCmd()
	if err := root.Execute(); err != nil {
		msg := strings.TrimPrefix(err.Error(), "Error: ")
		fmt.Fprintln(os.Stderr, "Error: "+msg)

		// Show usage hint when the error is about an unknown command or
		// missing/wrong arguments so the user can see what's available.
		if isUsageError(err) {
			fmt.Fprintln(os.Stderr)
			// Find the deepest matched command to show its usage.
			cmd, _, _ := root.Find(os.Args[1:])
			if cmd != nil {
				cmd.Usage()
			}
		}
		os.Exit(1)
	}
}

// isUsageError returns true for errors where showing usage/help would be
// helpful: unknown commands, wrong number of arguments, missing required flags.
func isUsageError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "unknown command") ||
		strings.Contains(msg, "missing required argument") ||
		strings.Contains(msg, "too many arguments") ||
		strings.Contains(msg, "required flag")
}

// clientInfoFor names this CLI, the command and the AI coding agent (if
// one runs the CLI) on every request, so that the Oodle servers can tell
// CLI traffic apart from other API callers.
func clientInfoFor(cmd *cobra.Command) api.ClientInfo {
	command := strings.TrimSpace(
		strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()),
	)
	return api.ClientInfo{
		Version: version,
		Command: command,
		Agent:   skills.DetectAgent(),
	}
}
