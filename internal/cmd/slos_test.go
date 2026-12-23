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
	method, path string
	body         map[string]any
}

// runSLOs runs one command against a server that gives status and answer
// to each request, and returns the output and the requests.
func runSLOs(t *testing.T, format output.Format, status int, answer string, args ...string) (string, []sloRequest, error) {
	t.Helper()
	var got []sloRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := sloRequest{method: r.Method, path: r.URL.Path}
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
	} {
		_, _, err := runSLOs(t, output.FormatTable, 409, `{"errors":[{"message":"`+reason+`"}]}`, args...)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%v: err = %v, want the reason", args, err)
		}
	}
}
