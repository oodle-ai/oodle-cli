package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

// newSLOCorrectionsCmd returns the `oodle slos corrections` command tree.
func newSLOCorrectionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "corrections",
		Aliases: []string{"correction"},
		Short:   "Manage the times that do not count against SLOs",
		Long: `Manage SLO corrections. A correction is a time that does not count against an
SLO, such as a planned maintenance. It can also be in the past.

An SLO of kind events leaves out the events of that time. An SLO of kind
monitor leaves out the time. An SLO of kind time_slice counts the time as good.`,
	}
	cmd.AddCommand(newSLOCorrectionsListCmd())
	cmd.AddCommand(newSLOCorrectionsGetCmd())
	cmd.AddCommand(newSLOCorrectionsCreateCmd())
	cmd.AddCommand(newSLOCorrectionsUpdateCmd())
	cmd.AddCommand(newSLOCorrectionsDeleteCmd())
	return cmd
}

// sloCorrectionRow is a correction in a table. SLO is the ID or the query,
// because a correction has only one of them.
type sloCorrectionRow struct {
	ID, SLO, Category, Start, End, Duration, Repeats, Timezone, Description string
}

func sloCorrectionRows(corrections ...client.SLOCorrection) []sloCorrectionRow {
	rows := make([]sloCorrectionRow, 0, len(corrections))
	for _, c := range corrections {
		row := sloCorrectionRow{
			ID: deref(c.Id), SLO: deref(c.SloId), Category: c.Category, Start: c.Start.Format(time.RFC3339),
			Repeats: deref(c.Rrule), Timezone: deref(c.Timezone), Description: deref(c.Description),
		}
		if row.SLO == "" {
			row.SLO = deref(c.SloQuery)
		}
		length := time.Duration(deref(c.DurationSecs)) * time.Second
		if c.End != nil {
			row.End = c.End.Format(time.RFC3339)
			length = c.End.Sub(c.Start)
		}
		row.Duration = length.String()
		rows = append(rows, row)
	}
	return rows
}

func sloCorrectionColumns() []output.Column {
	return []output.Column{
		{Header: "ID", Field: "ID"},
		{Header: "SLO", Field: "SLO"},
		{Header: "CATEGORY", Field: "Category"},
		{Header: "START", Field: "Start"},
		{Header: "END", Field: "End"},
		{Header: "DURATION", Field: "Duration"},
		{Header: "REPEATS", Field: "Repeats"},
		{Header: "TIMEZONE", Field: "Timezone"},
		{Header: "DESCRIPTION", Field: "Description"},
	}
}

func printSLOCorrection(cmd *cobra.Command, body []byte, resp *client.SLOCorrectionBody) error {
	if resp == nil {
		return fmt.Errorf("unexpected empty response")
	}
	return printBodyOrTable(cmd, body, sloCorrectionRows(resp.Correction), sloCorrectionColumns())
}

func newSLOCorrectionsListCmd() *cobra.Command {
	var slo string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List SLO corrections, newest first",
		Example: `  oodle slos corrections list
  oodle slos corrections list --slo <slo id>`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			params := &client.ListSloCorrectionsParams{}
			if slo != "" {
				params.SloId = &slo
			}
			resp, err := getClient(cmd).Inner.ListSloCorrectionsWithResponse(cmd.Context(), getInstance(cmd), params)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			corrections := deref(resp.JSON200.Corrections)
			if corrections == nil {
				corrections = []client.SLOCorrection{}
			}
			return printListOrRows(cmd, corrections, sloCorrectionRows(corrections...), sloCorrectionColumns())
		},
	}
	cmd.Flags().StringVar(&slo, "slo", "", "Show only the corrections that apply to the SLO with this ID")
	return cmd
}

func newSLOCorrectionsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Get an SLO correction",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := getClient(cmd).Inner.GetSloCorrectionWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			return printSLOCorrection(cmd, resp.Body, resp.JSON200)
		},
	}
}

// readSLOCorrectionBody makes a request body from a file. The body of a create
// has a request ID, and the body of an update has none.
func readSLOCorrectionBody(path, requestID string) (*bytes.Reader, error) {
	correction, err := readObjectFile(path, "correction")
	if err != nil {
		return nil, err
	}
	request := map[string]any{"correction": correction}
	if requestID != "" {
		request["request_id"] = requestID
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(body), nil
}

func addSLOCorrectionFileFlag(cmd *cobra.Command, file *string) {
	cmd.Flags().StringVarP(file, "file", "f", "", "Path to JSON or YAML file with the correction (required)")
	_ = cmd.MarkFlagRequired("file")
}

func newSLOCorrectionsCreateCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an SLO correction from a JSON or YAML file",
		Long: `Create an SLO correction from a JSON or YAML file.

A correction for one time has a start and an end:

  slo_id: <slo id>
  category: Scheduled Maintenance
  description: Database upgrade
  start: 2027-01-09T02:00:00Z
  end: 2027-01-09T04:00:00Z

A correction that repeats has an rrule and a duration_secs, and no end. The
start is the start of the first occurrence. With a timezone, each occurrence
keeps its local time when the clocks change:

  slo_query: env:prod -team:payments service:(web-* OR api)
  category: Outside Business Hours
  start: 2027-01-09T00:00:00-05:00
  rrule: FREQ=WEEKLY;BYDAY=SA,SU
  duration_secs: 86400
  timezone: America/New_York

Set slo_id for one SLO, or slo_query for all SLOs with matching labels. A
query also applies to SLOs that match later.

The category is Scheduled Maintenance, Outside Business Hours, Deployment or
Other. The rrule can have FREQ (DAILY, WEEKLY, MONTHLY or YEARLY), INTERVAL,
COUNT, UNTIL and BYDAY.`,
		Example: `  oodle slos corrections create -f correction.yaml`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readSLOCorrectionBody(file, uuid.NewString())
			if err != nil {
				return err
			}
			resp, err := getClient(cmd).Inner.CreateSloCorrectionWithBodyWithResponse(api.WithSafeRetry(cmd.Context()), getInstance(cmd), "application/json", body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			return printSLOCorrection(cmd, resp.Body, resp.JSON200)
		},
	}
	addSLOCorrectionFileFlag(cmd, &file)
	return cmd
}

func newSLOCorrectionsUpdateCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Replace an SLO correction with the one in a JSON or YAML file",
		Long: `Replace an SLO correction with the one in a JSON or YAML file.

The file replaces the whole correction. To change one field, run
'oodle slos corrections get <id> -o yaml', edit the output, and give it here.

The slo_id and the slo_query cannot change, and the file can leave them out. A
correction for one time cannot become one that repeats, or the reverse. For
such a change, delete the correction and create a new one.`,
		Example: `  oodle slos corrections get <id> -o yaml > correction.yaml
  oodle slos corrections update <id> -f correction.yaml`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := readSLOCorrectionBody(file, "")
			if err != nil {
				return err
			}
			resp, err := getClient(cmd).Inner.UpdateSloCorrectionWithBodyWithResponse(cmd.Context(), getInstance(cmd), args[0], "application/json", body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			return printSLOCorrection(cmd, resp.Body, resp.JSON200)
		},
	}
	addSLOCorrectionFileFlag(cmd, &file)
	return cmd
}

func newSLOCorrectionsDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete an SLO correction, so that its time counts again",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirmAction(fmt.Sprintf("Delete SLO correction %q? Its time then counts again.", args[0]), forceFlag(cmd)) {
				return fmt.Errorf("aborted")
			}
			resp, err := getClient(cmd).Inner.DeleteSloCorrectionWithResponse(cmd.Context(), getInstance(cmd), args[0])
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted SLO correction %s\n", args[0])
			return nil
		},
	}
}
