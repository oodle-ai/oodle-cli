package cmd

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

// newVirtualMetricsCmd returns the `oodle virtual-metrics` command tree.
func newVirtualMetricsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "virtual-metrics",
		Aliases: []string{"vm", "virtual-metric"},
		Short:   "Manage virtual metrics (CSV lookup tables)",
		Long: `Manage virtual metrics. A virtual metric turns a CSV into a metric that
PromQL can read. The header has the label names, and each row is a series with
the value 1. Join it with your other metrics to add labels that they do not
have, such as the team that owns a warehouse:

  sum by (team) (
    warehouse_cost * on (warehouse) group_left (team) warehouse_team_info
  )

The label in on() must have a different value in each row. Queries see a change
within a minute, for past data too. A CSV has at most 5000 data rows, 32 columns
and 1 MiB.`,
	}
	cmd.AddCommand(newVirtualMetricsListCmd())
	cmd.AddCommand(newVirtualMetricsGetCmd())
	cmd.AddCommand(newVirtualMetricsCreateCmd())
	cmd.AddCommand(newVirtualMetricsUpdateCmd())
	cmd.AddCommand(newVirtualMetricsDeleteCmd())
	return cmd
}

func virtualMetricColumns() []output.Column {
	return []output.Column{
		{Header: "METRIC", Field: "MetricName"},
		{Header: "SERIES", Field: "SeriesCount"},
		{Header: "COLUMNS", Field: "Columns"},
		{Header: "DESCRIPTION", Field: "Description"},
	}
}

func newVirtualMetricsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List virtual metrics, without their CSV",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.ListVirtualMetricsWithResponse(cmd.Context(), getInstance(cmd))
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return printBodyOrTable(cmd, resp.Body, *resp.JSON200, virtualMetricColumns())
		},
	}
}

// getVirtualMetric reads one virtual metric. The body holds the response as
// the server sent it, for JSON and YAML output.
func getVirtualMetric(cmd *cobra.Command, name string) (*client.VirtualMetric, []byte, error) {
	resp, err := getClient(cmd).Inner.GetVirtualMetricWithResponse(cmd.Context(), getInstance(cmd), name)
	if err != nil {
		return nil, nil, fmt.Errorf("API request failed: %w", err)
	}
	if resp.StatusCode() >= 300 {
		return nil, nil, api.CheckResponse(resp.HTTPResponse, resp.Body)
	}
	if resp.JSON200 == nil {
		return nil, nil, fmt.Errorf("unexpected empty response")
	}
	return resp.JSON200, resp.Body, nil
}

func newVirtualMetricsGetCmd() *cobra.Command {
	var csvOnly bool
	cmd := &cobra.Command{
		Use:   "get <metric-name>",
		Short: "Get a virtual metric",
		Long: `Get a virtual metric. Use --csv to print only its CSV, for example to edit it
and give it to 'oodle virtual-metrics update'.`,
		Example: `  oodle virtual-metrics get warehouse_team_info
  oodle virtual-metrics get warehouse_team_info --csv > warehouses.csv`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			metric, body, err := getVirtualMetric(cmd, args[0])
			if err != nil {
				return err
			}
			if csvOnly {
				if metric.Csv == nil {
					return fmt.Errorf("the server returned no CSV for %s", args[0])
				}
				_, err := io.WriteString(cmd.OutOrStdout(), *metric.Csv)
				return err
			}
			return printBodyOrTable(cmd, body, metric, virtualMetricColumns())
		},
	}
	cmd.Flags().BoolVar(&csvOnly, "csv", false, "Print only the CSV")
	return cmd
}

// readCSVFile reads the CSV at path, or standard input when path is "-".
func readCSVFile(cmd *cobra.Command, path string) (string, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return string(data), nil
}

func newVirtualMetricsCreateCmd() *cobra.Command {
	var file, description string
	cmd := &cobra.Command{
		Use:   "create <metric-name>",
		Short: "Create a virtual metric from a CSV file",
		Long: `Create a virtual metric from a CSV file. The usual ending of the name is
"_info". Use a name that no other metric has: queries on that name read only
the CSV.`,
		Example: `  oodle virtual-metrics create warehouse_team_info --csv warehouses.csv
  oodle virtual-metrics create warehouse_team_info --csv - --description "Owners" < warehouses.csv`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			csv, err := readCSVFile(cmd, file)
			if err != nil {
				return err
			}
			req := client.CreateVirtualMetricRequest{MetricName: args[0], Csv: csv, Description: &description}
			resp, err := getClient(cmd).Inner.CreateVirtualMetricWithResponse(cmd.Context(), getInstance(cmd), req)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return printBodyOrTable(cmd, resp.Body, resp.JSON200, virtualMetricColumns())
		},
	}
	cmd.Flags().StringVar(&file, "csv", "", "Path to the CSV file, or - for standard input (required)")
	cmd.Flags().StringVar(&description, "description", "", "Description of the metric")
	_ = cmd.MarkFlagRequired("csv")
	return cmd
}

func newVirtualMetricsUpdateCmd() *cobra.Command {
	var file, description string
	cmd := &cobra.Command{
		Use:   "update <metric-name>",
		Short: "Change the CSV or the description of a virtual metric",
		Long: `Change the CSV or the description of a virtual metric. A flag that you leave
out keeps the stored value. A new CSV replaces the stored one: rows that are
not in the file are deleted.`,
		Example: `  oodle virtual-metrics update warehouse_team_info --csv warehouses.csv
  oodle virtual-metrics update warehouse_team_info --description "Warehouse owners"`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			setCSV, setDescription := cmd.Flags().Changed("csv"), cmd.Flags().Changed("description")
			if !setCSV && !setDescription {
				return fmt.Errorf("give --csv or --description, or both")
			}
			req := client.UpdateVirtualMetricRequest{Description: &description}
			if setCSV {
				csv, err := readCSVFile(cmd, file)
				if err != nil {
					return err
				}
				req.Csv = csv
			}
			// The server replaces both fields, so read the one that is not given.
			if !setCSV || !setDescription {
				stored, _, err := getVirtualMetric(cmd, args[0])
				if err != nil {
					return err
				}
				if !setDescription {
					req.Description = &stored.Description
				}
				if !setCSV {
					if stored.Csv == nil {
						return fmt.Errorf("the server returned no CSV for %s", args[0])
					}
					req.Csv = *stored.Csv
				}
			}
			resp, err := getClient(cmd).Inner.UpdateVirtualMetricWithResponse(cmd.Context(), getInstance(cmd), args[0], req)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return printBodyOrTable(cmd, resp.Body, resp.JSON200, virtualMetricColumns())
		},
	}
	cmd.Flags().StringVar(&file, "csv", "", "Path to the new CSV file, or - for standard input")
	cmd.Flags().StringVar(&description, "description", "", "New description")
	return cmd
}

func newVirtualMetricsDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <metric-name>",
		Short: "Delete a virtual metric",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirmAction(fmt.Sprintf("Delete virtual metric %q?", args[0]), forceFlag(cmd)) {
				return fmt.Errorf("aborted")
			}
			resp, err := getClient(cmd).Inner.DeleteVirtualMetricWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted virtual metric %s\n", args[0])
			return nil
		},
	}
}
