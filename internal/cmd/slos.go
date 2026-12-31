package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

// newSLOsCmd returns the `oodle slos` command tree.
func newSLOsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "slos",
		Aliases: []string{"slo"},
		Short:   "Manage SLOs (service level objectives)",
		Long: `Manage SLOs. An SLO is the share of good events, or of good time, in a
rolling window, and the target for that share. An SLO can have up to 3
windows, and a status for each group of its label values.

Oodle keeps each SLO as a group of recording rules, which write the metrics
oodle_slo_sli_ratio and oodle_slo_target with the ID of the SLO in the label
slo_id. To read the current value of an SLO, query those metrics.
The targets of the other windows have the label slo_window, and a warning
target has slo_level="warning". For the target of the first window, query
oodle_slo_target{slo_window="", slo_level=""}.

An SLO can have two alerts, which Oodle makes and changes with it: one on the
error budget that is used, and one on the burn rate. Set them in the field
"alerts" of the file for 'create' and 'update'.

A time that must not count, such as a planned maintenance, is a correction.
See 'oodle slos corrections'. A deleted SLO can come back for 30 days. See
'oodle slos deleted' and 'oodle slos restore'.`,
	}
	cmd.AddCommand(newSLOsListCmd())
	cmd.AddCommand(newSLOsGetCmd())
	cmd.AddCommand(newSLOsCreateCmd())
	cmd.AddCommand(newSLOsUpdateCmd())
	cmd.AddCommand(newSLOsDeleteCmd())
	cmd.AddCommand(newSLOsDeletedCmd())
	cmd.AddCommand(newSLOsRestoreCmd())
	cmd.AddCommand(newSLOCorrectionsCmd())
	return cmd
}

// sloRow is an SLO in a table. The windows and their targets are lists in
// the same order, so that each target can be read with its window.
type sloRow struct {
	ID, Name, Kind, Service, Env, Windows, Targets, Source string
}

func sloRows(slos ...client.SLO) []sloRow {
	rows := make([]sloRow, 0, len(slos))
	for _, s := range slos {
		windows := []string{deref(s.Window)}
		targets := []string{formatPercent(s.TargetPercent)}
		for _, w := range deref(s.MoreWindows) {
			windows = append(windows, w.Window)
			targets = append(targets, formatPercent(w.TargetPercent))
		}
		rows = append(rows, sloRow{
			ID: deref(s.Id), Name: s.Name, Kind: deref(s.Kind), Service: deref(s.Service), Env: deref(s.Env),
			Windows: strings.Join(windows, ", "), Targets: strings.Join(targets, ", "), Source: deref(s.Source),
		})
	}
	return rows
}

func formatPercent(v float32) string { return strconv.FormatFloat(float64(v), 'g', -1, 32) }

func sloColumns() []output.Column {
	return []output.Column{
		{Header: "ID", Field: "ID"},
		{Header: "NAME", Field: "Name"},
		{Header: "KIND", Field: "Kind"},
		{Header: "SERVICE", Field: "Service"},
		{Header: "ENV", Field: "Env"},
		{Header: "WINDOW", Field: "Windows"},
		{Header: "TARGET %", Field: "Targets"},
		{Header: "SOURCE", Field: "Source"},
	}
}

// printListOrRows prints a list as the API gives it, or its rows when the
// format has columns.
func printListOrRows(cmd *cobra.Command, list, rows any, columns []output.Column) error {
	switch format := getOutputFormat(cmd); format {
	case output.FormatTable, output.FormatCSV:
		return output.Print(cmd.OutOrStdout(), format, rows, columns)
	default:
		return output.Print(cmd.OutOrStdout(), format, list, columns)
	}
}

func newSLOsListCmd() *cobra.Command {
	var service string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List SLOs",
		Example: `  oodle slos list
  oodle slos list --service checkout`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.ListSlosWithResponse(cmd.Context(), getInstance(cmd))
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			slos := []client.SLO{}
			if resp.JSON200.Slos != nil {
				for _, s := range *resp.JSON200.Slos {
					if service == "" || deref(s.Service) == service {
						slos = append(slos, s)
					}
				}
			}
			return printListOrRows(cmd, slos, sloRows(slos...), sloColumns())
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Show only the SLOs of this service")
	return cmd
}

func newSLOsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get an SLO",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.GetSloWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			return printSLO(cmd, resp.Body, resp.JSON200)
		},
	}
}

func printSLO(cmd *cobra.Command, body []byte, resp *client.SLOResponse) error {
	if resp == nil || resp.Slo == nil {
		return fmt.Errorf("unexpected empty response")
	}
	return printBodyOrTable(cmd, body, sloRows(*resp.Slo), sloColumns())
}

// readObjectFile reads the object of a request from a file. The file holds
// the object itself, or the object under key, which is what 'get' prints.
func readObjectFile(path, key string) (map[string]any, error) {
	raw, err := readInputFileJSON(path)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if inner, ok := object[key].(map[string]any); ok {
		object = inner
	}
	return object, nil
}

// readSLOBody makes a request body from a file. The body of a create has a
// request ID, and the body of an update has none.
func readSLOBody(path string, dryRun bool, requestID string) (*bytes.Reader, error) {
	slo, err := readObjectFile(path, "slo")
	if err != nil {
		return nil, err
	}
	request := map[string]any{"slo": slo, "dry_run": dryRun}
	if requestID != "" {
		request["request_id"] = requestID
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(body), nil
}

func addSLOFileFlags(cmd *cobra.Command, file *string, dryRun *bool) {
	cmd.Flags().StringVarP(file, "file", "f", "", "Path to JSON or YAML file with the SLO (required)")
	cmd.Flags().BoolVar(dryRun, "dry-run", false, "Check the SLO and store nothing")
	_ = cmd.MarkFlagRequired("file")
}

func newSLOsCreateCmd() *cobra.Command {
	var file string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an SLO from a JSON or YAML file",
		Long: `Create an SLO from a JSON or YAML file.

The file holds name, target_percent, good_expr and total_expr, and optionally
window, more_windows, service, env, description, warning_percent, group_by,
interval_secs, labels, editors, kind and alerts:

  name: Checkout availability
  service: checkout
  window: 7d
  target_percent: 99.9
  more_windows:
    - window: 30d
      target_percent: 99.5
  good_expr: sum_over_time((sum(increase(http_requests_total{service="checkout",code!~"5.."}[5m])) or vector(0))[7d:5m])
  total_expr: sum_over_time((sum(increase(http_requests_total{service="checkout"}[5m])) or vector(0))[7d:5m])
  alerts:
    error_budget:
      critical_percent: 75
      warning_percent: 50
      notifier_ids: [<notifier id>]
    burn_rate:
      period: 1h

The field "kind" tells what the SLO measures. It cannot change later.

  events      The share of good events. This is the default.
  time_slice  The share of good time. The good_expr is 1 in a good interval
              and 0 in a bad one, and there is no total_expr.
  monitor     The share of time in which no monitor of monitor_ids has a
              critical alert. Oodle writes the good_expr. To get the IDs, run
              'oodle monitors list'.

    name: Checkout uptime
    kind: monitor
    monitor_ids: [<monitor id>]
    target_percent: 99.9

Each expression must return one series with no labels. With group_by, it must
return one series for each group, such as sum by (region) (...). Count a short time, such
as 5 minutes, and add the counts up over the window, with a step equal to the
inner range. A plain range
such as increase(http_requests_total[7d]) is slower, and it cannot read more
than 7 days.

The alerts are optional, and each can be on its own:

  error_budget  Alerts when this percent of the error budget is used. The
                default for critical_percent is 75.
  burn_rate     Alerts when the budget is used too fast. The period is 1h for a
                sudden outage, 6h for a lasting problem, or 24h for a slow
                leak. Without burn_rate, Oodle uses the recommended limit.

An empty alert, such as "error_budget: {}", uses the defaults. To get the IDs
of the notifiers, run 'oodle notifiers list'.

The editors are the emails of the users who can change the SLO, together with
its creator and the admins. Without them, every user with the Editor role can.

Oodle gives the SLO its ID. The first value comes a few minutes later.`,
		Example: `  oodle slos create -f slo.yaml --dry-run
  oodle slos create -f slo.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// With the request ID, the server makes one SLO for all
			// attempts, so a lost answer does not make a second one.
			body, err := readSLOBody(file, dryRun, uuid.NewString())
			if err != nil {
				return err
			}
			resp, err := getClient(cmd).Inner.CreateSloWithBodyWithResponse(api.WithSafeRetry(cmd.Context()), getInstance(cmd), "application/json", body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "The SLO is valid. Nothing was stored.")
				return nil
			}
			return printSLO(cmd, resp.Body, resp.JSON200)
		},
	}
	addSLOFileFlags(cmd, &file, &dryRun)
	return cmd
}

func newSLOsUpdateCmd() *cobra.Command {
	var file string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Replace an SLO with the SLO in a JSON or YAML file",
		Long: `Replace an SLO with the SLO in a JSON or YAML file.

The file replaces the whole SLO. To change one field, run
'oodle slos get <id> -o yaml', edit the output, and give it here. The ID and
the history stay.

The alerts change with the name, the window and the expressions. A file with no
"alerts" keeps them, and "alerts: {}" deletes them. In the same way, a file with
no "editors" keeps them, and "editors: []" lets every user with the Editor role
change the SLO.

After a change of an SLO with the source "datadog", the next Datadog migration
leaves the SLO as it is in Oodle.`,
		Example: `  oodle slos get <id> -o yaml > slo.yaml
  oodle slos update <id> -f slo.yaml`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readSLOBody(file, dryRun, "")
			if err != nil {
				return err
			}
			resp, err := getClient(cmd).Inner.UpdateSloWithBodyWithResponse(cmd.Context(), getInstance(cmd), args[0], "application/json", body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "The SLO is valid. Nothing was stored.")
				return nil
			}
			return printSLO(cmd, resp.Body, resp.JSON200)
		},
	}
	addSLOFileFlags(cmd, &file, &dryRun)
	return cmd
}

func newSLOsDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete an SLO, its recording rules and its alerts",
		Long: `Delete an SLO, its recording rules and its alerts. Its metrics stop, so another
monitor that reads them gets no more data. The next Datadog migration can make an SLO
with the source "datadog" again.

For 30 days, 'oodle slos restore <id>' brings the SLO back.`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirmAction(fmt.Sprintf("Delete SLO %q, its recording rules and its alerts?", args[0]), forceFlag(cmd)) {
				return fmt.Errorf("aborted")
			}
			resp, err := getClient(cmd).Inner.DeleteSloWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted SLO %s\n", args[0])
			return nil
		},
	}
}

// deletedSLORow is a deleted SLO in a table.
type deletedSLORow struct {
	sloRow
	DeletedBy, DeletedAt string
}

func newSLOsDeletedCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "deleted",
		Short: "List the SLOs that were deleted in the last 30 days",
		Long: `List the SLOs that were deleted in the last 30 days, newest first. To bring one
back, run 'oodle slos restore <id>'.`,
		Example: `  oodle slos deleted`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.ListDeletedSlosWithResponse(cmd.Context(), getInstance(cmd))
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			deleted := deref(resp.JSON200.Slos)
			if deleted == nil {
				deleted = []client.DeletedSLO{}
			}
			rows := make([]deletedSLORow, 0, len(deleted))
			for _, d := range deleted {
				rows = append(rows, deletedSLORow{
					sloRow:    sloRows(d.Slo)[0],
					DeletedBy: deref(d.DeletedBy),
					DeletedAt: d.DeletedAt.Format(time.RFC3339),
				})
			}
			return printListOrRows(cmd, deleted, rows, []output.Column{
				{Header: "ID", Field: "ID"},
				{Header: "NAME", Field: "Name"},
				{Header: "SERVICE", Field: "Service"},
				{Header: "ENV", Field: "Env"},
				{Header: "DELETED BY", Field: "DeletedBy"},
				{Header: "DELETED AT", Field: "DeletedAt"},
			})
		},
	}
}

func newSLOsRestoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "restore <id>",
		Short: "Restore a deleted SLO",
		Long: `Restore an SLO that was deleted in the last 30 days, with its ID, its history,
its corrections and its editors. Its alerts are new monitors.

To get the ID, run 'oodle slos deleted'.`,
		Example: `  oodle slos restore <id>`,
		Args:    exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.RestoreSloWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			return printSLO(cmd, resp.Body, resp.JSON200)
		},
	}
}
