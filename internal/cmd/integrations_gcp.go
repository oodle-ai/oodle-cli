package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

const gcpIntegrationType = "GCP"

// newGcpCmd returns the `oodle integrations gcp` subcommand tree, exposing
// CRUD against GCP Cloud Monitoring metric-pull integrations. An integration
// created here holds one GCP project.
func newGcpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gcp",
		Short: "Manage GCP Cloud Monitoring metric-pull integrations",
		Long: `Manage the GCP projects that Oodle pulls Cloud Monitoring metrics from.

Each project names a service account in the project that Oodle impersonates.
Grant the Oodle principal (shown in the output as oodlePrincipal) the Service
Account Token Creator role on that service account before you add the project:
the server checks the access when it saves the project.

By default Oodle collects every metric of every service. Use --services and
--metric-filter to collect less.`,
	}
	cmd.AddCommand(newGcpAddCmd())
	cmd.AddCommand(newGcpListCmd())
	cmd.AddCommand(newGcpUpdateCmd())
	cmd.AddCommand(newGcpDeleteCmd())
	return cmd
}

// gcpListRow is the per-project projection rendered by `gcp list`. An older
// integration can hold several projects, so a row is a project, not an
// integration. The full payload is available via `-o json`.
type gcpListRow struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Services string `json:"services"`
	Filters  string `json:"filters"`
	Status   string `json:"status"`
}

func gcpListColumns() []output.Column {
	return []output.Column{
		{Header: "ID", Field: "ID"},
		{Header: "PROJECT", Field: "Project"},
		{Header: "SERVICES", Field: "Services"},
		{Header: "FILTERS", Field: "Filters"},
		{Header: "STATUS", Field: "Status"},
	}
}

const gcpServicesFlagHelp = "Comma-separated Cloud Monitoring services to collect from, given as the start of their " +
	"metric types (e.g. compute.googleapis.com,kubernetes.io). Without it, Oodle collects from every service."

const gcpMetricFilterFlagHelp = "Metric name filter for one service, as SERVICE:include=P1,P2 or SERVICE:exclude=P1,P2 " +
	"(repeatable, one per service). Patterns match the metric names that Oodle shows, such as " +
	"gcp_gce_instance_cpu_utilization; for a distribution metric, match the name without the _bucket, _sum, " +
	"_count, _avg, _p95 and _p99 suffixes. * and ? are wildcards and case is ignored. When --services is set, " +
	"each filter must name one of its services. " +
	"Example: --metric-filter 'compute.googleapis.com:include=gcp_gce_instance_cpu_*'."

func newGcpAddCmd() *cobra.Command {
	var (
		file           string
		project        string
		serviceAccount string
		servicesFlag   string
		metricFilters  []string
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a GCP project to pull Cloud Monitoring metrics from",
		Long: `Create a GCP metric-pull integration for one project.

The backend checks that Oodle can impersonate the service account and read
Cloud Monitoring before it saves the project, so a missing grant surfaces in
the response. Pass --file to provide a full JSON/YAML payload instead of the
flag-based form.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := getClient(cmd)
			instance := getInstance(cmd)
			format := getOutputFormat(cmd)
			ctx := cmd.Context()

			var body client.CreateIntegrationsJSONRequestBody
			if file != "" {
				if err := readInputFile(file, &body); err != nil {
					return err
				}
			} else {
				if err := requireFlags(cmd, "project", "service-account"); err != nil {
					return err
				}
				var err error
				body, err = buildGcpCreateBody(gcpBuildInputs{
					project:        project,
					serviceAccount: serviceAccount,
					services:       splitAndTrim(servicesFlag),
					metricFilters:  metricFilters,
				})
				if err != nil {
					return err
				}
			}

			resp, err := c.Inner.CreateIntegrationsWithResponse(ctx, instance, body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return output.Print(cmd.OutOrStdout(), format, resp.JSON200, nil)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Path to JSON/YAML file with the full CreateIntegrationRequest payload (mutually exclusive with the structured flags below)")
	cmd.Flags().StringVar(&project, "project", "", "ID of the GCP project (not its number or display name)")
	cmd.Flags().StringVar(&serviceAccount, "service-account", "", "Address of the service account in the project that Oodle impersonates")
	cmd.Flags().StringVar(&servicesFlag, "services", "", gcpServicesFlagHelp)
	cmd.Flags().StringArrayVar(&metricFilters, "metric-filter", nil, gcpMetricFilterFlagHelp)
	return cmd
}

func newGcpListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the GCP projects that Oodle pulls metrics from",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := getClient(cmd)
			instance := getInstance(cmd)
			format := getOutputFormat(cmd)

			resp, err := c.Inner.ListIntegrationsWithResponse(cmd.Context(), instance)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}

			rows := []gcpListRow{}
			if resp.JSON200 != nil {
				for _, entry := range *resp.JSON200 {
					if entry.Type == nil || *entry.Type != gcpIntegrationType {
						continue
					}
					rows = append(rows, gcpRowsFromIntegration(entry)...)
				}
			}
			return output.Print(cmd.OutOrStdout(), format, rows, gcpListColumns())
		},
	}
}

func newGcpUpdateCmd() *cobra.Command {
	var (
		file           string
		project        string
		serviceAccount string
		servicesFlag   string
		allServices    bool
		metricFilters  []string
		clearFilters   bool
		statusFlag     string
	)
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a GCP metric-pull integration",
		Long: `Patch a GCP project. Flag-based updates overlay the provided fields on the
project's current configuration; omit a flag to leave its value untouched.
Pass --file to send a full PatchIntegration payload instead.

An older integration can hold several projects. Name the one to change with
--project; the other projects are sent back unchanged.`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := getClient(cmd)
			instance := getInstance(cmd)
			format := getOutputFormat(cmd)
			ctx := cmd.Context()
			id := args[0]

			var body client.PatchIntegrationsByIdJSONRequestBody
			if file != "" {
				if err := readInputFile(file, &body); err != nil {
					return err
				}
			} else {
				existing, err := fetchGcpIntegration(ctx, c, instance, id)
				if err != nil {
					return err
				}
				body, err = buildGcpPatchBody(existing, gcpPatchInputs{
					project:        project,
					serviceAccount: flagValue(cmd, "service-account", serviceAccount),
					services:       flagSlice(cmd, "services", servicesFlag),
					allServices:    allServices,
					metricFilters:  metricFilters,
					clearFilters:   clearFilters,
					status:         flagValue(cmd, "status", statusFlag),
				})
				if err != nil {
					return err
				}
			}

			resp, err := c.Inner.PatchIntegrationsByIdWithResponse(ctx, instance, id, body)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return output.Print(cmd.OutOrStdout(), format, resp.JSON200, nil)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Path to JSON/YAML file with a full PatchIntegration payload")
	cmd.Flags().StringVar(&project, "project", "", "Project to change, needed only when the integration holds more than one")
	cmd.Flags().StringVar(&serviceAccount, "service-account", "", "Replacement service account address")
	cmd.Flags().StringVar(&servicesFlag, "services", "", "Replacement comma-separated Cloud Monitoring services to collect from")
	cmd.Flags().BoolVar(&allServices, "all-services", false, "Collect from every service again")
	cmd.Flags().StringArrayVar(&metricFilters, "metric-filter", nil, gcpMetricFilterFlagHelp+" Supplying --metric-filter at all replaces all existing metric filters.")
	cmd.Flags().BoolVar(&clearFilters, "clear-metric-filters", false, "Remove all metric name filters, so that Oodle pulls every metric of each collected service")
	cmd.Flags().StringVar(&statusFlag, "status", "", "Replacement integration status (e.g. ACTIVE, INACTIVE)")
	cmd.MarkFlagsMutuallyExclusive("services", "all-services")
	cmd.MarkFlagsMutuallyExclusive("metric-filter", "clear-metric-filters")
	return cmd
}

func newGcpDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a GCP metric-pull integration",
		Long: `Delete a GCP integration and every project it holds. Oodle stops pulling
their metrics.`,
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := getClient(cmd)
			instance := getInstance(cmd)
			id := args[0]

			if !confirmAction(fmt.Sprintf("Delete GCP integration %q?", id), forceFlag(cmd)) {
				return fmt.Errorf("aborted")
			}
			resp, err := c.Inner.DeleteIntegrationsByIdWithResponse(cmd.Context(), instance, id)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted GCP integration %s\n", id)
			return nil
		},
	}
}

type gcpBuildInputs struct {
	project        string
	serviceAccount string
	services       []string
	metricFilters  []string
}

func buildGcpCreateBody(in gcpBuildInputs) (client.CreateIntegrationsJSONRequestBody, error) {
	project := client.GCPProject{
		Project:                stringPtr(in.project),
		CustomerServiceAccount: stringPtr(in.serviceAccount),
		Services:               stringSlicePtr(in.services),
	}
	if len(in.metricFilters) > 0 {
		filters, err := parseGcpMetricFilterFlags(in.metricFilters)
		if err != nil {
			return client.CreateIntegrationsJSONRequestBody{}, err
		}
		project.MetricNameFilters = &filters
	}

	var tsd client.CreateIntegrationRequest_TypeSpecificData
	if err := tsd.FromGCPIntegration(client.GCPIntegration{Projects: &[]client.GCPProject{project}}); err != nil {
		return client.CreateIntegrationsJSONRequestBody{}, fmt.Errorf("encoding typeSpecificData: %w", err)
	}
	// Status is left out so that the server applies the type's initial
	// status.
	return client.CreateIntegrationsJSONRequestBody{
		Type:             gcpIntegrationType,
		TypeSpecificData: &tsd,
	}, nil
}

type gcpPatchInputs struct {
	// project picks the project to change in an integration that holds
	// more than one.
	project        string
	serviceAccount *string
	// services replaces the stored services when it is not nil.
	services *[]string
	// allServices sends an empty list, which collects from every service.
	allServices bool
	// metricFilters replaces all stored filters when it has items.
	metricFilters []string
	// clearFilters sends an empty list, which removes all stored filters.
	clearFilters bool
	status       *string
}

// buildGcpPatchBody overlays user-provided patch flags onto the chosen project
// of the integration. The server writes the whole projects list, so every
// project goes back, changed or not.
func buildGcpPatchBody(existing client.GCPIntegration, in gcpPatchInputs) (client.PatchIntegrationsByIdJSONRequestBody, error) {
	projects := []client.GCPProject{}
	if existing.Projects != nil {
		projects = append(projects, *existing.Projects...)
	}
	index, err := gcpProjectIndex(projects, in.project)
	if err != nil {
		return client.PatchIntegrationsByIdJSONRequestBody{}, err
	}

	updated := projects[index]
	if in.serviceAccount != nil {
		updated.CustomerServiceAccount = in.serviceAccount
	}
	switch {
	case in.allServices:
		updated.Services = &[]string{}
	case in.services != nil:
		services := append([]string{}, *in.services...)
		updated.Services = &services
	}
	// Without either flag, the filters read from the server go back
	// unchanged.
	switch {
	case in.clearFilters:
		updated.MetricNameFilters = &[]client.GCPMetricNameFilter{}
	case len(in.metricFilters) > 0:
		filters, err := parseGcpMetricFilterFlags(in.metricFilters)
		if err != nil {
			return client.PatchIntegrationsByIdJSONRequestBody{}, err
		}
		updated.MetricNameFilters = &filters
	}
	projects[index] = updated

	var tsd client.PatchIntegration_TypeSpecificData
	if err := tsd.FromGCPIntegration(client.GCPIntegration{Projects: &projects}); err != nil {
		return client.PatchIntegrationsByIdJSONRequestBody{}, fmt.Errorf("encoding typeSpecificData: %w", err)
	}
	typ := gcpIntegrationType
	body := client.PatchIntegrationsByIdJSONRequestBody{
		Type:             &typ,
		TypeSpecificData: &tsd,
	}
	if in.status != nil {
		body.Status = in.status
	}
	return body, nil
}

// gcpProjectIndex finds the project to change. An integration with one
// project needs no --project; one with several needs it, so that a change
// never lands on a project the user did not mean.
func gcpProjectIndex(projects []client.GCPProject, name string) (int, error) {
	if name == "" {
		switch len(projects) {
		case 0:
			return 0, fmt.Errorf("the integration holds no project")
		case 1:
			return 0, nil
		default:
			return 0, fmt.Errorf(
				"the integration holds %d projects (%s): name one with --project",
				len(projects), strings.Join(gcpProjectNames(projects), ", "),
			)
		}
	}
	for i, p := range projects {
		if p.Project != nil && *p.Project == name {
			return i, nil
		}
	}
	return 0, fmt.Errorf(
		"the integration has no project %q; it holds %s",
		name, strings.Join(gcpProjectNames(projects), ", "),
	)
}

func gcpProjectNames(projects []client.GCPProject) []string {
	names := make([]string, 0, len(projects))
	for _, p := range projects {
		if p.Project != nil && *p.Project != "" {
			names = append(names, *p.Project)
		}
	}
	return names
}

// fetchGcpIntegration GETs the integration and asserts it is a GCP variant.
func fetchGcpIntegration(ctx context.Context, c *api.Client, instance, id string) (client.GCPIntegration, error) {
	resp, err := c.Inner.GetIntegrationsByIdWithResponse(ctx, instance, id)
	if err != nil {
		return client.GCPIntegration{}, fmt.Errorf("fetching integration %s: %w", id, err)
	}
	if resp.StatusCode() >= 300 {
		return client.GCPIntegration{}, api.CheckResponse(resp.HTTPResponse, resp.Body)
	}
	if resp.JSON200 == nil {
		return client.GCPIntegration{}, fmt.Errorf("integration %s: empty response", id)
	}
	got := resp.JSON200
	if got.Type == nil || *got.Type != gcpIntegrationType {
		return client.GCPIntegration{}, fmt.Errorf("integration %s is not a %s integration", id, gcpIntegrationType)
	}
	if got.TypeSpecificData == nil {
		return client.GCPIntegration{}, fmt.Errorf("integration %s: missing typeSpecificData", id)
	}
	gcp, err := got.TypeSpecificData.AsGCPIntegration()
	if err != nil {
		return client.GCPIntegration{}, fmt.Errorf("decoding typeSpecificData for %s: %w", id, err)
	}
	return gcp, nil
}

// parseGcpMetricFilterFlags reads --metric-filter values. The server does the
// full validation; this rejects only values that cannot be read.
func parseGcpMetricFilterFlags(values []string) ([]client.GCPMetricNameFilter, error) {
	filters := make([]client.GCPMetricNameFilter, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		service, mode, patterns, err := splitGcpMetricFilterFlag(raw)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[service]; ok {
			return nil, fmt.Errorf("invalid --metric-filter %q: service %s has more than one filter", raw, service)
		}
		seen[service] = struct{}{}

		filter := client.GCPMetricNameFilter{Service: service}
		if mode == "include" {
			filter.IncludeOnly = &patterns
		} else {
			filter.ExcludeOnly = &patterns
		}
		filters = append(filters, filter)
	}
	return filters, nil
}

func splitGcpMetricFilterFlag(raw string) (service, mode string, patterns []string, err error) {
	for _, candidate := range []string{"include", "exclude"} {
		before, after, found := strings.Cut(raw, ":"+candidate+"=")
		if !found {
			continue
		}
		service = strings.TrimSpace(before)
		patterns = splitAndTrim(after)
		if service == "" || len(patterns) == 0 {
			break
		}
		return service, candidate, patterns, nil
	}
	return "", "", nil, fmt.Errorf(
		"invalid --metric-filter %q: expected SERVICE:include=P1,P2 or SERVICE:exclude=P1,P2, "+
			"for example compute.googleapis.com:include=gcp_gce_instance_cpu_*",
		raw,
	)
}

func gcpRowsFromIntegration(entry client.Integration) []gcpListRow {
	base := gcpListRow{}
	if entry.Id != nil {
		base.ID = *entry.Id
	}
	if entry.Status != nil {
		base.Status = *entry.Status
	}
	if entry.TypeSpecificData == nil {
		return []gcpListRow{base}
	}
	gcp, err := entry.TypeSpecificData.AsGCPIntegration()
	if err != nil || gcp.Projects == nil || len(*gcp.Projects) == 0 {
		return []gcpListRow{base}
	}

	rows := make([]gcpListRow, 0, len(*gcp.Projects))
	for _, p := range *gcp.Projects {
		row := base
		if p.Project != nil {
			row.Project = *p.Project
		}
		if p.Status != nil && *p.Status != "" {
			row.Status = *p.Status
		}
		row.Services = "all"
		if p.Services != nil && len(*p.Services) > 0 {
			row.Services = strings.Join(*p.Services, ",")
		}
		row.Filters = gcpFilterSummary(p.MetricNameFilters)
		rows = append(rows, row)
	}
	return rows
}

// gcpFilterSummary gives one short cell per project, such as
// "compute.googleapis.com:include(2)". The patterns are in `-o json`.
func gcpFilterSummary(filters *[]client.GCPMetricNameFilter) string {
	if filters == nil || len(*filters) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(*filters))
	for _, f := range *filters {
		switch {
		case f.IncludeOnly != nil && len(*f.IncludeOnly) > 0:
			parts = append(parts, fmt.Sprintf("%s:include(%d)", f.Service, len(*f.IncludeOnly)))
		case f.ExcludeOnly != nil && len(*f.ExcludeOnly) > 0:
			parts = append(parts, fmt.Sprintf("%s:exclude(%d)", f.Service, len(*f.ExcludeOnly)))
		}
	}
	return strings.Join(parts, " ")
}
