package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"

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
		Long: `Manage SLOs. An SLO is the share of good events in a rolling window, and
the target for that share.

Oodle keeps each SLO as a group of recording rules, which write the metrics
oodle_slo_sli_ratio and oodle_slo_target with the ID of the SLO in the label
slo_id. To read the current value of an SLO, query those metrics.

An SLO can have two alerts, which Oodle makes and changes with it: one on the
error budget that is used, and one on the burn rate. Set them in the field
"alerts" of the file for 'create' and 'update'.`,
	}
	cmd.AddCommand(newSLOsListCmd())
	cmd.AddCommand(newSLOsGetCmd())
	cmd.AddCommand(newSLOsCreateCmd())
	cmd.AddCommand(newSLOsUpdateCmd())
	cmd.AddCommand(newSLOsDeleteCmd())
	return cmd
}

func sloColumns() []output.Column {
	return []output.Column{
		{Header: "ID", Field: "Id"},
		{Header: "NAME", Field: "Name"},
		{Header: "SERVICE", Field: "Service"},
		{Header: "ENV", Field: "Env"},
		{Header: "WINDOW", Field: "Window"},
		{Header: "TARGET %", Field: "TargetPercent"},
		{Header: "SOURCE", Field: "Source"},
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
			return output.Print(cmd.OutOrStdout(), getOutputFormat(cmd), slos, sloColumns())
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
	return printBodyOrTable(cmd, body, []client.SLO{*resp.Slo}, sloColumns())
}

// readSLOBody makes a request body from a file. The file holds the SLO
// itself, or the SLO under "slo", which is what 'slos get' prints.
func readSLOBody(path string, dryRun bool) (*bytes.Reader, error) {
	raw, err := readInputFileJSON(path)
	if err != nil {
		return nil, err
	}
	var slo map[string]any
	if err := json.Unmarshal(raw, &slo); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if inner, ok := slo["slo"].(map[string]any); ok {
		slo = inner
	}
	body, err := json.Marshal(map[string]any{"slo": slo, "dry_run": dryRun})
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
window, service, env, warning_percent, interval_secs, labels and alerts:

  name: Checkout availability
  service: checkout
  window: 7d
  target_percent: 99.9
  good_expr: sum_over_time((sum(increase(http_requests_total{service="checkout",code!~"5.."}[5m])) or vector(0))[7d:5m])
  total_expr: sum_over_time((sum(increase(http_requests_total{service="checkout"}[5m])) or vector(0))[7d:5m])
  alerts:
    error_budget:
      critical_percent: 75
      warning_percent: 50
      notifier_ids: [<notifier id>]
    burn_rate:
      period: 1h

Each expression must return one series with no labels. Count a short time, such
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

Oodle gives the SLO its ID. The first value comes a few minutes later.`,
		Example: `  oodle slos create -f slo.yaml --dry-run
  oodle slos create -f slo.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readSLOBody(file, dryRun)
			if err != nil {
				return err
			}
			resp, err := getClient(cmd).Inner.CreateSloWithBodyWithResponse(cmd.Context(), getInstance(cmd), "application/json", body)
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
"alerts" keeps them, and "alerts: {}" deletes them.

After a change of an SLO with the source "datadog", the next Datadog migration
leaves the SLO as it is in Oodle.`,
		Example: `  oodle slos get <id> -o yaml > slo.yaml
  oodle slos update <id> -f slo.yaml`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readSLOBody(file, dryRun)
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
with the source "datadog" again.`,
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
