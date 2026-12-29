package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oodle-ai/oodle-cli/internal/output"
)

const testVirtualMetric = `{"metric_name":"team_info","description":"Owners","columns":["pod","team"],` +
	`"series_count":1,"csv":"pod,team\na,data\n","created_at_epoch_ms":1,"updated_at_epoch_ms":2}`

// virtualMetricsServer answers each request with the metric and records the
// requests in order.
func virtualMetricsServer(t *testing.T, status int) (string, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, testVirtualMetric)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls
}

func writeTestCSV(t *testing.T, csv string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "in.csv")
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVirtualMetricsGetCSV(t *testing.T) {
	url, _ := virtualMetricsServer(t, 200)
	// --csv must win over the output format, so that a redirect gives a
	// file that update accepts.
	out, err := runLogMetricsCmd(t, url, newVirtualMetricsGetCmd(), output.FormatJSON, "team_info", "--csv")
	if err != nil {
		t.Fatal(err)
	}
	if want := "pod,team\na,data\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestVirtualMetricsCreateSendsFile(t *testing.T) {
	url, calls := virtualMetricsServer(t, 200)
	path := writeTestCSV(t, "pod\nx\n")
	out, err := runLogMetricsCmd(t, url, newVirtualMetricsCreateCmd(), output.FormatTable,
		"team_info", "--csv", path, "--description", "Owners")
	if err != nil {
		t.Fatal(err)
	}
	body, ok := strings.CutPrefix((*calls)[0], "POST /v1/api/instance/inst/virtual-metrics ")
	if !ok || !jsonEqual(t, []byte(body), []byte(`{"metric_name":"team_info","csv":"pod\nx\n","description":"Owners"}`)) {
		t.Errorf("request = %s", (*calls)[0])
	}
	if !strings.Contains(out, "team_info") {
		t.Errorf("output = %s", out)
	}
}

func TestVirtualMetricsUpdateKeepsOmittedField(t *testing.T) {
	path := writeTestCSV(t, "pod\nx\n")
	tests := []struct {
		name  string
		args  []string
		calls int
		want  map[string]string
	}{
		{"csv only", []string{"--csv", path}, 2, map[string]string{"csv": "pod\nx\n", "description": "Owners"}},
		{"description only", []string{"--description", ""}, 2, map[string]string{"csv": "pod,team\na,data\n", "description": ""}},
		{"both", []string{"--csv", path, "--description", "New"}, 1, map[string]string{"csv": "pod\nx\n", "description": "New"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, calls := virtualMetricsServer(t, 200)
			if _, err := runLogMetricsCmd(t, url, newVirtualMetricsUpdateCmd(), output.FormatJSON,
				append([]string{"team_info"}, tt.args...)...); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != tt.calls {
				t.Fatalf("calls = %q", *calls)
			}
			body, ok := strings.CutPrefix((*calls)[tt.calls-1], "PUT /v1/api/instance/inst/virtual-metrics/team_info ")
			want, _ := json.Marshal(tt.want)
			if !ok || !jsonEqual(t, []byte(body), want) {
				t.Errorf("request = %s, want body %s", (*calls)[tt.calls-1], want)
			}
		})
	}
}

func TestVirtualMetricsUpdateStopsWhenReadFails(t *testing.T) {
	// A write after a failed read would replace the stored CSV with an empty one.
	url, calls := virtualMetricsServer(t, 404)
	_, err := runLogMetricsCmd(t, url, newVirtualMetricsUpdateCmd(), output.FormatJSON, "team_info", "--description", "x")
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(*calls) != 1 || !strings.HasPrefix((*calls)[0], "GET ") {
		t.Errorf("calls = %q", *calls)
	}
}

func TestVirtualMetricsUpdateNeedsAChange(t *testing.T) {
	url, calls := virtualMetricsServer(t, 200)
	if _, err := runLogMetricsCmd(t, url, newVirtualMetricsUpdateCmd(), output.FormatJSON, "team_info"); err == nil {
		t.Fatal("expected an error")
	}
	if len(*calls) != 0 {
		t.Errorf("calls = %q", *calls)
	}
}
