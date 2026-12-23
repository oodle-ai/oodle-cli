package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/output"
)

const sloYAML = `name: Checkout availability
service: checkout
window: 7d
target_percent: 99.9
good_expr: sum(increase(good_total[7d]))
total_expr: sum(increase(all_total[7d]))
`

type sloRequest struct {
	method, path, query string
	body                map[string]any
}

// runSLOs runs one command against a server that gives status and answer
// to each request, and returns the output and the requests.
func runSLOs(t *testing.T, format output.Format, status int, answer string, args ...string) (string, []sloRequest, error) {
	t.Helper()
	var got []sloRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := sloRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery}
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req.body); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
		}
		got = append(got, req)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)

	root := &cobra.Command{Use: "oodle", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("force", false, "")
	root.AddCommand(newSLOsCmd())
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(append([]string{"slos"}, args...))
	ctx := withClient(context.Background(), newTestClient(t, srv.URL))
	ctx = withOutput(ctx, format)
	ctx = withInstance(ctx, "inst")
	err := root.ExecuteContext(ctx)
	return buf.String(), got, err
}

func writeSLO(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "slo.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const slosPath = "/v1/api/instance/inst/slos"

func TestSLOsListFiltersByService(t *testing.T) {
	answer := `{"slos":[
		{"id":"a","name":"Checkout","service":"checkout","target_percent":99.9,"good_expr":"g","total_expr":"t"},
		{"id":"b","name":"Search","service":"search","target_percent":99,"good_expr":"g","total_expr":"t"},
		{"id":"c","name":"No service","target_percent":99,"good_expr":"g","total_expr":"t"}]}`
	out, _, err := runSLOs(t, output.FormatTable, 200, answer, "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Checkout", "Search", "No service", "99.9"} {
		if !strings.Contains(out, want) {
			t.Errorf("list has no %q:\n%s", want, out)
		}
	}
	out, _, err = runSLOs(t, output.FormatTable, 200, answer, "list", "--service", "checkout")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Checkout") || strings.Contains(out, "Search") || strings.Contains(out, "No service") {
		t.Errorf("--service checkout gave:\n%s", out)
	}
}

func TestSLOsListWithNoSLOsPrintsAnEmptyJSONList(t *testing.T) {
	out, _, err := runSLOs(t, output.FormatJSON, 200, `{"slos":null}`, "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "[]" {
		t.Errorf("got %q, want []", out)
	}
}

func TestSLOsCreateSendsTheFile(t *testing.T) {
	want := map[string]any{
		"name": "Checkout availability", "service": "checkout", "window": "7d", "target_percent": 99.9,
		"good_expr": "sum(increase(good_total[7d]))", "total_expr": "sum(increase(all_total[7d]))",
	}
	// 'slos get' prints the SLO under "slo", so that form must work too.
	nested := "slo:\n  " + strings.ReplaceAll(strings.TrimSpace(sloYAML), "\n", "\n  ") + "\n"
	for name, file := range map[string]string{"plain": sloYAML, "output of get": nested} {
		t.Run(name, func(t *testing.T) {
			out, got, err := runSLOs(t, output.FormatTable, 200,
				`{"slo":{"id":"new-id","name":"Checkout availability","target_percent":99.9,"good_expr":"g","total_expr":"t"}}`,
				"create", "-f", writeSLO(t, file))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].method != http.MethodPost || got[0].path != slosPath {
				t.Fatalf("requests = %+v", got)
			}
			if !reflect.DeepEqual(got[0].body["slo"], want) || got[0].body["dry_run"] != false {
				t.Errorf("body = %v", got[0].body)
			}
			if !strings.Contains(out, "new-id") {
				t.Errorf("output has no ID:\n%s", out)
			}
		})
	}
}

func TestSLOsSendAndPrintTheAlerts(t *testing.T) {
	file := writeSLO(t, sloYAML+"alerts:\n  error_budget: {}\n  burn_rate:\n    period: 6h\n    notifier_ids: [n1]\n")
	want := map[string]any{
		"error_budget": map[string]any{},
		"burn_rate":    map[string]any{"period": "6h", "notifier_ids": []any{"n1"}},
	}
	out, got, err := runSLOs(t, output.FormatJSON, 200,
		`{"slo":{"id":"a","name":"n","target_percent":99,"good_expr":"g","alerts":{"burn_rate":{"period":"6h","burn_rate":5.6}}}}`,
		"create", "-f", file)
	if err != nil {
		t.Fatal(err)
	}
	if slo, _ := got[0].body["slo"].(map[string]any); !reflect.DeepEqual(slo["alerts"], want) {
		t.Errorf("alerts = %v, want %v", slo["alerts"], want)
	}
	if !strings.Contains(out, "5.6") {
		t.Errorf("output has no burn rate:\n%s", out)
	}

	// Without the field, the server keeps the alerts. An empty one deletes them.
	for text, has := range map[string]bool{sloYAML: false, sloYAML + "alerts: {}\n": true} {
		_, got, err := runSLOs(t, output.FormatJSON, 200, `{"slo":{"id":"a","name":"n","target_percent":99,"good_expr":"g"}}`,
			"update", "a", "-f", writeSLO(t, text))
		if err != nil {
			t.Fatal(err)
		}
		slo, _ := got[0].body["slo"].(map[string]any)
		if _, ok := slo["alerts"]; ok != has {
			t.Errorf("alerts sent = %v, want %v", ok, has)
		}
	}
}

func TestSLOsDryRunSaysThatNothingWasStored(t *testing.T) {
	file := writeSLO(t, sloYAML)
	for _, args := range [][]string{{"create"}, {"update", "a"}} {
		out, got, err := runSLOs(t, output.FormatTable, 200, `{"slo":null}`, append(args, "-f", file, "--dry-run")...)
		if err != nil {
			t.Fatal(err)
		}
		if got[0].body["dry_run"] != true || !strings.Contains(out, "Nothing was stored") {
			t.Errorf("%v: body = %v, output = %q", args, got[0].body, out)
		}
	}
}

func TestSLOsUpdateAndDeleteUseTheID(t *testing.T) {
	_, got, err := runSLOs(t, output.FormatTable, 200,
		`{"slo":{"id":"a","name":"n","target_percent":99,"good_expr":"g","total_expr":"t"}}`,
		"update", "a", "-f", writeSLO(t, sloYAML))
	if err != nil {
		t.Fatal(err)
	}
	if got[0].method != http.MethodPut || got[0].path != slosPath+"/a" {
		t.Errorf("update request = %+v", got[0])
	}
	out, got, err := runSLOs(t, output.FormatTable, 200, "{}", "delete", "a", "--force")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].method != http.MethodDelete || got[0].path != slosPath+"/a" || !strings.Contains(out, "Deleted SLO a") {
		t.Errorf("delete request = %+v, output = %q", got[0], out)
	}
}

func TestSLOsShowTheReasonOfTheServer(t *testing.T) {
	const reason = "this SLO comes from Datadog"
	file := writeSLO(t, sloYAML)
	for _, args := range [][]string{
		{"list"}, {"get", "a"}, {"create", "-f", file}, {"update", "a", "-f", file}, {"delete", "a", "--force"},
		{"deleted"}, {"restore", "a"}, {"corrections", "list"}, {"corrections", "get", "a"},
		{"corrections", "create", "-f", file}, {"corrections", "update", "a", "-f", file},
		{"corrections", "delete", "a", "--force"},
	} {
		_, _, err := runSLOs(t, output.FormatTable, 409, `{"errors":[{"message":"`+reason+`"}]}`, args...)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%v: err = %v, want the reason", args, err)
		}
	}
}

func TestSLOsTableShowsEachWindowWithItsTarget(t *testing.T) {
	out, _, err := runSLOs(t, output.FormatCSV, 200, `{"slos":[{"id":"a","name":"Uptime","kind":"monitor","window":"7d",
		"target_percent":99.9,"more_windows":[{"window":"30d","target_percent":99.5},{"window":"90d","target_percent":99}]}]}`, "list")
	if err != nil {
		t.Fatal(err)
	}
	want := `a,Uptime,monitor,,,"7d, 30d, 90d","99.9, 99.5, 99",`
	if !strings.Contains(out, "WINDOW") || !strings.Contains(out, want) {
		t.Errorf("got:\n%s\nwant a line %s", out, want)
	}
}

func TestSLOsSendTheNewFields(t *testing.T) {
	file := writeSLO(t, `name: Uptime
kind: monitor
monitor_ids: [m1]
target_percent: 99.9
description: What we promise
group_by: [region]
editors: []
more_windows:
  - {window: 30d, target_percent: 99.5}
`)
	want := map[string]any{
		"name": "Uptime", "kind": "monitor", "monitor_ids": []any{"m1"}, "target_percent": 99.9,
		"description": "What we promise", "group_by": []any{"region"}, "editors": []any{},
		"more_windows": []any{map[string]any{"window": "30d", "target_percent": 99.5}},
	}
	for _, args := range [][]string{{"create"}, {"update", "a"}} {
		_, got, err := runSLOs(t, output.FormatJSON, 200, `{"slo":{"id":"a","name":"Uptime","target_percent":99.9}}`,
			append(args, "-f", file)...)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[0].body["slo"], want) {
			t.Errorf("%v: slo = %v, want %v", args, got[0].body["slo"], want)
		}
	}
}

func TestSLOsCreateSendsANewRequestIDEachTime(t *testing.T) {
	file := writeSLO(t, sloYAML)
	seen := map[any]bool{}
	for range 2 {
		_, got, err := runSLOs(t, output.FormatJSON, 200, `{"slo":{"id":"a","name":"n","target_percent":99}}`, "create", "-f", file)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := got[0].body["request_id"].(string)
		if uuid.Validate(id) != nil || seen[id] {
			t.Errorf("request_id = %q, want a new UUID", id)
		}
		seen[id] = true
	}
}

func TestSLOsDeletedAndRestore(t *testing.T) {
	answer := `{"slos":[{"slo":{"id":"a","name":"Checkout","target_percent":99.9},"deleted_by":"a@example.com","deleted_at":"2027-01-02T03:04:05Z"}]}`
	out, got, err := runSLOs(t, output.FormatTable, 200, answer, "deleted")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].method != http.MethodGet || got[0].path != "/v1/api/instance/inst/deleted-slos" {
		t.Errorf("request = %+v", got[0])
	}
	for _, want := range []string{"Checkout", "a@example.com", "2027-01-02T03:04:05Z"} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q:\n%s", want, out)
		}
	}

	out, _, err = runSLOs(t, output.FormatJSON, 200, `{"slos":null}`, "deleted")
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("got %q, %v, want []", out, err)
	}

	out, got, err = runSLOs(t, output.FormatTable, 200, `{"slo":{"id":"a","name":"Checkout","target_percent":99.9}}`, "restore", "a")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].method != http.MethodPost || got[0].path != "/v1/api/instance/inst/deleted-slos/a/restore" || !strings.Contains(out, "Checkout") {
		t.Errorf("request = %+v, output:\n%s", got[0], out)
	}
}

const correctionsPath = "/v1/api/instance/inst/slo-corrections"

func TestSLOCorrectionsList(t *testing.T) {
	answer := `{"corrections":[
		{"id":"c1","slo_id":"a","category":"Deployment","start":"2027-01-09T02:00:00Z","end":"2027-01-09T04:00:00Z","timezone":"UTC"},
		{"id":"c2","slo_query":"env:prod","category":"Other","start":"2027-01-09T05:00:00Z","rrule":"FREQ=WEEKLY","duration_secs":86400}]}`
	out, got, err := runSLOs(t, output.FormatCSV, 200, answer, "corrections", "list", "--slo", "a")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].path != correctionsPath || got[0].query != "slo_id=a" {
		t.Errorf("request = %+v", got[0])
	}
	for _, want := range []string{
		"c1,a,Deployment,2027-01-09T02:00:00Z,2027-01-09T04:00:00Z,2h0m0s,,UTC,",
		"c2,env:prod,Other,2027-01-09T05:00:00Z,,24h0m0s,FREQ=WEEKLY,,",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q:\n%s", want, out)
		}
	}

	out, got, err = runSLOs(t, output.FormatJSON, 200, `{"corrections":null}`, "corrections", "list")
	if err != nil || strings.TrimSpace(out) != "[]" || got[0].query != "" {
		t.Errorf("got %q, %v, query %q, want [] and no query", out, err, got[0].query)
	}
}

func TestSLOCorrectionsWrite(t *testing.T) {
	const answer = `{"correction":{"id":"c1","slo_id":"a","category":"Deployment","start":"2027-01-09T02:00:00Z","end":"2027-01-09T04:00:00Z"}}`
	const plain = "slo_id: a\ncategory: Deployment\nstart: 2027-01-09T02:00:00Z\nend: 2027-01-09T04:00:00Z\n"
	want := map[string]any{"correction": map[string]any{
		"slo_id": "a", "category": "Deployment", "start": "2027-01-09T02:00:00Z", "end": "2027-01-09T04:00:00Z",
	}}
	nested := "correction:\n  " + strings.ReplaceAll(strings.TrimSpace(plain), "\n", "\n  ") + "\n"
	for _, tt := range []struct {
		file, method, path string
		args               []string
	}{
		{plain, http.MethodPost, correctionsPath, []string{"create"}},
		{nested, http.MethodPut, correctionsPath + "/c1", []string{"update", "c1"}},
	} {
		out, got, err := runSLOs(t, output.FormatTable, 200, answer,
			append(append([]string{"corrections"}, tt.args...), "-f", writeSLO(t, tt.file))...)
		if err != nil {
			t.Fatal(err)
		}
		// Only a create has a request ID: the server then finds the first try.
		id, _ := got[0].body["request_id"].(string)
		if _, err := uuid.Parse(id); (err == nil) != (tt.method == http.MethodPost) {
			t.Errorf("%v: request_id = %q", tt.args, id)
		}
		delete(got[0].body, "request_id")
		if got[0].method != tt.method || got[0].path != tt.path || !reflect.DeepEqual(got[0].body, want) {
			t.Errorf("%v: request = %+v", tt.args, got[0])
		}
		if !strings.Contains(out, "c1") {
			t.Errorf("%v: output has no ID:\n%s", tt.args, out)
		}
	}

	out, got, err := runSLOs(t, output.FormatTable, 200, "{}", "corrections", "delete", "c1", "--force")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].method != http.MethodDelete || got[0].path != correctionsPath+"/c1" || !strings.Contains(out, "Deleted SLO correction c1") {
		t.Errorf("delete request = %+v, output = %q", got[0], out)
	}
}
