package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/oodle-ai/oodle-cli/internal/output"
)

func TestNewGcpCmd_Structure(t *testing.T) {
	cmd := newGcpCmd()
	want := []string{"add", "delete", "list", "update"}
	if got := subcommandNames(cmd); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("subcommands = %v, want %v", got, want)
	}
	if findSubcommand(newIntegrationsCmd(), "gcp") == nil {
		t.Error("integrations: missing subcommand 'gcp'")
	}
}

func TestGcpAddCmd_FlagsRequired(t *testing.T) {
	cmd := newGcpAddCmd()
	cmd.SetContext(baseAzureCtx())
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	err := cmd.RunE(cmd, []string{})
	if err == nil {
		t.Fatal("expected error when required flags are missing")
	}
	for _, f := range []string{"--project", "--service-account"} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error %q does not mention %s", err.Error(), f)
		}
	}
}

// gcpServer answers GET with getBody and records the JSON body of the
// write request as a generic map, so that a test can tell an absent field
// from an empty list.
func gcpServer(t *testing.T, getBody string, written *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			fmt.Fprint(w, getBody)
		case http.MethodPost, http.MethodPatch, http.MethodPut:
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, written); err != nil {
				t.Fatalf("decoding request body: %v", err)
			}
			fmt.Fprint(w, `{"id":"gcp-1","type":"GCP"}`)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
}

// projectsOf returns typeSpecificData.projects of a written body.
func projectsOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	tsd, ok := body["typeSpecificData"].(map[string]any)
	if !ok {
		t.Fatalf("typeSpecificData missing: %v", body)
	}
	raw, ok := tsd["projects"].([]any)
	if !ok {
		t.Fatalf("projects missing: %v", tsd)
	}
	projects := make([]map[string]any, 0, len(raw))
	for _, p := range raw {
		projects = append(projects, p.(map[string]any))
	}
	return projects
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGcpAddCmd_SendsServicesAndFilters(t *testing.T) {
	var written map[string]any
	srv := gcpServer(t, "", &written)
	defer srv.Close()

	cmd := newGcpAddCmd()
	cmd.SetContext(azureCtxWith(t, srv.URL))
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetArgs([]string{
		"--project", "acme-prod",
		"--service-account", "oodle@acme-prod.iam.gserviceaccount.com",
		"--services", "compute.googleapis.com, kubernetes.io",
		"--metric-filter", "compute.googleapis.com:include=gcp_gce_instance_cpu_*,gcp_gce_instance_uptime",
		"--metric-filter", "kubernetes.io:exclude=gcp_gke_pod_*",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if written["type"] != gcpIntegrationType {
		t.Errorf("type = %v", written["type"])
	}
	if _, ok := written["status"]; ok {
		t.Errorf("status = %v, want absent so the server applies its default", written["status"])
	}
	projects := projectsOf(t, written)
	if len(projects) != 1 {
		t.Fatalf("got %d projects, want 1", len(projects))
	}
	got := projects[0]
	if got["project"] != "acme-prod" || got["customerServiceAccount"] != "oodle@acme-prod.iam.gserviceaccount.com" {
		t.Errorf("project = %v", got)
	}
	if s := toJSON(t, got["services"]); s != `["compute.googleapis.com","kubernetes.io"]` {
		t.Errorf("services = %s", s)
	}
	want := `[{"includeOnly":["gcp_gce_instance_cpu_*","gcp_gce_instance_uptime"],"service":"compute.googleapis.com"},` +
		`{"excludeOnly":["gcp_gke_pod_*"],"service":"kubernetes.io"}]`
	if s := toJSON(t, got["metricNameFilters"]); s != want {
		t.Errorf("metricNameFilters = %s, want %s", s, want)
	}
}

// Without the selection flags, add sends neither field, which collects every
// metric of every service.
func TestGcpAddCmd_NoSelection(t *testing.T) {
	var written map[string]any
	srv := gcpServer(t, "", &written)
	defer srv.Close()

	cmd := newGcpAddCmd()
	cmd.SetContext(azureCtxWith(t, srv.URL))
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetArgs([]string{"--project", "acme-prod", "--service-account", "oodle@acme-prod.iam.gserviceaccount.com"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := projectsOf(t, written)[0]
	for _, key := range []string{"services", "metricNameFilters"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s = %v, want absent", key, got[key])
		}
	}
}

const gcpOneProjectGet = `{"id":"gcp-1","type":"GCP","status":"RECEIVING",
 "typeSpecificData":{"projects":[{"project":"acme-prod",
   "customerServiceAccount":"oodle@acme-prod.iam.gserviceaccount.com",
   "oodlePrincipal":"gcp-monitoring-integration@oodle-ai.iam.gserviceaccount.com",
   "status":"RECEIVING","createdAt":"2026-06-18T12:15:56Z",
   "services":["compute.googleapis.com"],
   "metricNameFilters":[{"service":"compute.googleapis.com","includeOnly":["gcp_gce_instance_*"]}]}]}}`

func runGcpUpdate(t *testing.T, getBody string, args ...string) (map[string]any, error) {
	t.Helper()
	var written map[string]any
	srv := gcpServer(t, getBody, &written)
	defer srv.Close()

	cmd := newGcpUpdateCmd()
	cmd.SetContext(azureCtxWith(t, srv.URL))
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return written, err
}

func TestGcpUpdateCmd(t *testing.T) {
	keptFilters := `[{"includeOnly":["gcp_gce_instance_*"],"service":"compute.googleapis.com"}]`
	tests := []struct {
		name        string
		args        []string
		wantSvc     string
		wantFilters string
	}{
		{
			// An update of another field sends the stored choice back.
			name:        "service account only",
			args:        []string{"gcp-1", "--service-account", "new@acme-prod.iam.gserviceaccount.com"},
			wantSvc:     `["compute.googleapis.com"]`,
			wantFilters: keptFilters,
		},
		{
			name:        "replace services",
			args:        []string{"gcp-1", "--services", "compute.googleapis.com,run.googleapis.com"},
			wantSvc:     `["compute.googleapis.com","run.googleapis.com"]`,
			wantFilters: keptFilters,
		},
		{
			name:        "all services",
			args:        []string{"gcp-1", "--all-services"},
			wantSvc:     `[]`,
			wantFilters: keptFilters,
		},
		{
			name:        "replace filters",
			args:        []string{"gcp-1", "--metric-filter", "compute.googleapis.com:exclude=gcp_gce_quota_*"},
			wantSvc:     `["compute.googleapis.com"]`,
			wantFilters: `[{"excludeOnly":["gcp_gce_quota_*"],"service":"compute.googleapis.com"}]`,
		},
		{
			name:        "clear filters",
			args:        []string{"gcp-1", "--clear-metric-filters"},
			wantSvc:     `["compute.googleapis.com"]`,
			wantFilters: `[]`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			written, err := runGcpUpdate(t, gcpOneProjectGet, test.args...)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := projectsOf(t, written)[0]
			if s := toJSON(t, got["services"]); s != test.wantSvc {
				t.Errorf("services = %s, want %s", s, test.wantSvc)
			}
			if s := toJSON(t, got["metricNameFilters"]); s != test.wantFilters {
				t.Errorf("metricNameFilters = %s, want %s", s, test.wantFilters)
			}
			if got["project"] != "acme-prod" {
				t.Errorf("project = %v", got["project"])
			}
		})
	}
}

// A server that does not return the new fields yet (an older api-server)
// must not get them back as empty lists: [] would clear a stored choice.
func TestGcpUpdateCmd_OlderServerLeavesFieldsOut(t *testing.T) {
	get := `{"id":"gcp-1","type":"GCP","typeSpecificData":{"projects":[{"project":"acme-prod",
	  "customerServiceAccount":"oodle@acme-prod.iam.gserviceaccount.com"}]}}`
	written, err := runGcpUpdate(t, get, "gcp-1", "--status", "INACTIVE")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := projectsOf(t, written)[0]
	for _, key := range []string{"services", "metricNameFilters"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s = %v, want absent", key, got[key])
		}
	}
}

const gcpTwoProjectGet = `{"id":"gcp-1","type":"GCP","typeSpecificData":{"projects":[
  {"project":"acme-prod","customerServiceAccount":"oodle@acme-prod.iam.gserviceaccount.com"},
  {"project":"acme-dev","customerServiceAccount":"oodle@acme-dev.iam.gserviceaccount.com"}]}}`

func TestGcpUpdateCmd_SeveralProjects(t *testing.T) {
	if _, err := runGcpUpdate(t, gcpTwoProjectGet, "gcp-1", "--services", "kubernetes.io"); err == nil ||
		!strings.Contains(err.Error(), "--project") {
		t.Errorf("err = %v, want a request for --project", err)
	}
	if _, err := runGcpUpdate(t, gcpTwoProjectGet, "gcp-1", "--project", "acme-qa", "--services", "kubernetes.io"); err == nil ||
		!strings.Contains(err.Error(), "acme-prod, acme-dev") {
		t.Errorf("err = %v, want the list of projects", err)
	}

	written, err := runGcpUpdate(t, gcpTwoProjectGet, "gcp-1", "--project", "acme-dev", "--services", "kubernetes.io")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	projects := projectsOf(t, written)
	if len(projects) != 2 {
		t.Fatalf("got %d projects, want both sent back", len(projects))
	}
	if _, ok := projects[0]["services"]; ok {
		t.Errorf("acme-prod services = %v, want untouched", projects[0]["services"])
	}
	if s := toJSON(t, projects[1]["services"]); s != `["kubernetes.io"]` {
		t.Errorf("acme-dev services = %s", s)
	}
}

func TestGcpUpdateCmd_ExclusiveFlags(t *testing.T) {
	for _, args := range [][]string{
		{"gcp-1", "--services", "kubernetes.io", "--all-services"},
		{"gcp-1", "--metric-filter", "kubernetes.io:include=gcp_gke_*", "--clear-metric-filters"},
	} {
		if _, err := runGcpUpdate(t, gcpOneProjectGet, args...); err == nil {
			t.Errorf("expected error for %v", args)
		}
	}
}

func TestParseGcpMetricFilterFlags(t *testing.T) {
	filters, err := parseGcpMetricFilterFlags([]string{
		"compute.googleapis.com:include=gcp_gce_instance_cpu_*, gcp_gce_instance_uptime",
		"kubernetes.io:exclude=*_p95",
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(filters) != 2 || filters[0].Service != "compute.googleapis.com" ||
		!reflect.DeepEqual(*filters[0].IncludeOnly, []string{"gcp_gce_instance_cpu_*", "gcp_gce_instance_uptime"}) ||
		filters[1].Service != "kubernetes.io" || !reflect.DeepEqual(*filters[1].ExcludeOnly, []string{"*_p95"}) {
		t.Errorf("filters = %s", toJSON(t, filters))
	}

	for _, bad := range [][]string{
		{"compute.googleapis.com"},
		{"compute.googleapis.com:keep=gcp_gce_*"},
		{":include=gcp_gce_*"},
		{"compute.googleapis.com:include="},
		{"kubernetes.io:include=A", "kubernetes.io:exclude=B"},
	} {
		if _, err := parseGcpMetricFilterFlags(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestGcpListCmd_RowPerProject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
		 {"id":"aws-1","type":"CLOUDWATCH_METRIC_PULL"},
		 {"id":"gcp-1","type":"GCP","status":"RECEIVING","typeSpecificData":{"projects":[
		   {"project":"acme-prod","status":"RECEIVING","services":["compute.googleapis.com"],
		    "metricNameFilters":[{"service":"compute.googleapis.com","includeOnly":["a","b"]}]},
		   {"project":"acme-dev","services":[],"metricNameFilters":[]}]}}]`)
	}))
	defer srv.Close()

	var out bytes.Buffer
	cmd := newGcpListCmd()
	cmd.SetContext(azureCtxWithFormat(t, srv.URL, output.FormatJSON))
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var rows []gcpListRow
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("decoding output %q: %v", out.String(), err)
	}
	want := []gcpListRow{
		{ID: "gcp-1", Project: "acme-prod", Services: "compute.googleapis.com", Filters: "compute.googleapis.com:include(2)", Status: "RECEIVING"},
		{ID: "gcp-1", Project: "acme-dev", Services: "all", Filters: "-", Status: "RECEIVING"},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %+v, want %+v", rows, want)
	}
}
