package cmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

const maxSiemSignals = 200

// newSIEMCmd returns the `oodle siem` command tree.
func newSIEMCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "siem",
		Short: "Read and triage SIEM signals",
		Long: `Read and triage SIEM signals.

A signal is one detection rule and one entity, such as an IP address, a user or
a host. New events of the same rule and entity add to the open signal. The
Editor or Admin role is necessary.`,
	}
	signals := &cobra.Command{
		Use:     "signals",
		Aliases: []string{"signal"},
		Short:   "List, read and triage SIEM signals",
	}
	signals.AddCommand(newSIEMSignalsListCmd())
	signals.AddCommand(newSIEMSignalsGetCmd())
	signals.AddCommand(newSIEMSignalsStatusCmd("ack", "Acknowledge signals", "acknowledged"))
	signals.AddCommand(newSIEMSignalsCloseCmd())
	signals.AddCommand(newSIEMSignalsStatusCmd("reopen", "Open signals again", "open"))
	signals.AddCommand(newSIEMSignalsAssignCmd())
	rules := &cobra.Command{
		Use:     "rules",
		Aliases: []string{"rule"},
		Short:   "Read the SIEM detection rules",
	}
	rules.AddCommand(newSIEMRulesListCmd())
	cmd.AddCommand(signals, rules)
	return cmd
}

func siemSignalColumns() []output.Column {
	return []output.Column{
		{Header: "ID", Field: "Id"},
		{Header: "SEVERITY", Field: "Severity"},
		{Header: "STATUS", Field: "Status"},
		{Header: "TITLE", Field: "Title"},
		{Header: "EVENTS", Field: "EventCount"},
		{Header: "LAST SEEN", Field: "LastSeen"},
		{Header: "ASSIGNEE", Field: "Assignee"},
	}
}

// checkValues refuses a value that the server does not know. The server
// would return no signals, and that reads as "no attack".
func checkValues(flag string, values, allowed []string) error {
	for _, v := range values {
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("invalid --%s %q: use %s", flag, v, strings.Join(allowed, ", "))
		}
	}
	return nil
}

func newSIEMSignalsListCmd() *cobra.Command {
	var start, end, entity, assignee, search string
	var severity, status, rule []string
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the signals that were active in a time range",
		Example: `  oodle siem signals list --severity critical,high --status open
  oodle siem signals list --start -7d --entity 203.0.113.9 -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkValues("severity", severity, []string{"critical", "high", "medium", "low", "info"}); err != nil {
				return err
			}
			if err := checkValues("status", status, []string{"open", "acknowledged", "closed"}); err != nil {
				return err
			}
			if limit < 1 || limit > maxSiemSignals {
				return fmt.Errorf("--limit must be from 1 to %d", maxSiemSignals)
			}
			if offset < 0 {
				return fmt.Errorf("--offset must not be negative")
			}
			from, err := parseTimeFlagMs(start)
			if err != nil {
				return fmt.Errorf("--start: %w", err)
			}
			to, err := parseTimeFlagMs(end)
			if err != nil {
				return fmt.Errorf("--end: %w", err)
			}
			params := &client.ListSiemSignalsParams{From: &from, To: &to, Limit: &limit, Offset: &offset}
			for _, x := range []struct {
				value  string
				target **string
			}{
				{strings.Join(severity, ","), &params.Severity},
				{strings.Join(status, ","), &params.Status},
				{strings.Join(rule, ","), &params.Rule},
				{entity, &params.Entity},
				{assignee, &params.Assignee},
				{search, &params.Search},
			} {
				if x.value != "" {
					*x.target = &x.value
				}
			}
			resp, err := getClient(cmd).Inner.ListSiemSignalsWithResponse(cmd.Context(), getInstance(cmd), params)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			rows := []client.OodleSiemSignal{}
			if resp.JSON200.Signals != nil {
				rows = *resp.JSON200.Signals
			}
			if next := offset + len(rows); next < resp.JSON200.Total {
				fmt.Fprintf(cmd.ErrOrStderr(), "Showing %d of %d signals. Use --offset %d for more.\n",
					len(rows), resp.JSON200.Total, next)
			}
			return output.Print(cmd.OutOrStdout(), getOutputFormat(cmd), rows, siemSignalColumns())
		},
	}
	f := cmd.Flags()
	f.StringVar(&start, "start", "-24h", "Start of the time range, at most 90 days before the end (e.g. -7d, RFC3339, or epoch)")
	f.StringVar(&end, "end", "now", "End of the time range")
	f.StringSliceVar(&severity, "severity", nil, "Severities: critical, high, medium, low, info")
	f.StringSliceVar(&status, "status", nil, "Statuses: open, acknowledged, closed")
	f.StringSliceVar(&rule, "rule", nil, "Rule IDs, from 'oodle siem rules list'")
	f.StringVar(&entity, "entity", "", "Exact IP address, user or host")
	f.StringVar(&assignee, "assignee", "", "Email of the assignee")
	f.StringVar(&search, "search", "", "Text in the title or the entity")
	f.IntVar(&limit, "limit", 50, "Most signals to return, up to 200")
	f.IntVar(&offset, "offset", 0, "Number of signals to skip")
	return cmd
}

func newSIEMSignalsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get a signal with its evidence and history",
		Long: `Get a signal. The JSON and YAML output also has the evidence, which is sample
log events of the attack, the triage history and the next steps.`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.GetSiemSignalWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return printBodyOrTable(cmd, resp.Body, []client.OodleSiemSignal{*resp.JSON200}, siemSignalColumns())
		},
	}
}

// updateSIEMSignals sends one change for all ids.
func updateSIEMSignals(cmd *cobra.Command, ids []string, body client.OodleApiServerAppsSiemUpdateSignalsRequest) error {
	if len(ids) > maxSiemSignals {
		return fmt.Errorf("give at most %d signals", maxSiemSignals)
	}
	body.Ids = &ids
	resp, err := getClient(cmd).Inner.UpdateSiemSignalsWithResponse(cmd.Context(), getInstance(cmd), body)
	if err != nil {
		return fmt.Errorf("API request failed: %w", err)
	}
	if resp.StatusCode() >= 300 {
		return api.CheckResponse(resp.HTTPResponse, resp.Body)
	}
	if resp.JSON200 == nil {
		return fmt.Errorf("unexpected empty response")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Updated %d\n", resp.JSON200.Updated)
	if n := resp.JSON200.Skipped; n > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "Skipped %d: a newer signal of the same rule and entity is open.\n", n)
	}
	return nil
}

func newSIEMSignalsStatusCmd(use, short, status string) *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:     use + " <id>...",
		Short:   short,
		Example: "  oodle siem signals " + use + " <id>",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := client.OodleApiServerAppsSiemUpdateSignalsRequest{Status: &status}
			if note != "" {
				body.Note = &note
			}
			return updateSIEMSignals(cmd, args, body)
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "Text for the history of the signal")
	return cmd
}

func newSIEMSignalsCloseCmd() *cobra.Command {
	var reason, note string
	cmd := &cobra.Command{
		Use:   "close <id>...",
		Short: "Close signals",
		Long: `Close signals. The reason sets what the same activity does next:

  true_positive   A real attack that you handled. It opens a new signal.
  false_positive  It stays quiet for 7 days, unless it gets more severe.
  expected        It stays quiet for 7 days, unless it gets more severe.`,
		Example: `  oodle siem signals close <id> --reason expected --note "Penetration test"`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkValues("reason", []string{reason}, []string{"true_positive", "false_positive", "expected"}); err != nil {
				return err
			}
			status := "closed"
			body := client.OodleApiServerAppsSiemUpdateSignalsRequest{Status: &status, CloseReason: &reason}
			if note != "" {
				body.Note = &note
			}
			return updateSIEMSignals(cmd, args, body)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "true_positive, false_positive or expected (required)")
	cmd.Flags().StringVar(&note, "note", "", "Text for the history of the signal")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

func newSIEMSignalsAssignCmd() *cobra.Command {
	var to string
	cmd := &cobra.Command{
		Use:   "assign <id>...",
		Short: "Assign signals to a person",
		Example: `  oodle siem signals assign <id> --to ana@example.com
  oodle siem signals assign <id> --to ""`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return updateSIEMSignals(cmd, args, client.OodleApiServerAppsSiemUpdateSignalsRequest{Assignee: &to})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", `Email of the person (required). "" removes the assignee`)
	_ = cmd.MarkFlagRequired("to")
	return cmd
}

func newSIEMRulesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the built-in and custom detection rules",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.ListSiemRulesWithResponse(cmd.Context(), getInstance(cmd))
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			rows := []client.OodleSiemRule{}
			if resp.JSON200.Rules != nil {
				rows = *resp.JSON200.Rules
			}
			return output.Print(cmd.OutOrStdout(), getOutputFormat(cmd), rows, []output.Column{
				{Header: "ID", Field: "Id"},
				{Header: "NAME", Field: "Name"},
				{Header: "SEVERITY", Field: "Severity"},
				{Header: "ENABLED", Field: "Enabled"},
				{Header: "BUILT-IN", Field: "BuiltIn"},
				{Header: "TACTIC", Field: "Tactic"},
			})
		},
	}
}
