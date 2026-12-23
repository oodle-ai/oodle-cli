package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/output"
)

type siemRequest struct {
	path  string
	query url.Values
	body  map[string]any
}

func runSIEM(t *testing.T, format output.Format, status int, answer string, args ...string) (string, []siemRequest, error) {
	t.Helper()
	var got []siemRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := siemRequest{path: r.Method + " " + r.URL.Path, query: r.URL.Query()}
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
	root.AddCommand(newSIEMCmd())
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(append([]string{"siem"}, args...))
	ctx := withClient(context.Background(), newTestClient(t, srv.URL))
	ctx = withOutput(ctx, format)
	ctx = withInstance(ctx, "inst")
	err := root.ExecuteContext(ctx)
	return buf.String(), got, err
}

const (
	siemPath   = "/v1/api/instance/inst/siem/"
	siemSignal = `{"id":"s1","ruleId":"r","ruleName":"Path traversal","severity":"critical","status":"open",
		"title":"Path traversal on shop.example.com","entity":"shop.example.com","entityType":"host","eventCount":3,
		"firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-01T01:00:00Z",
		"evidence":[{"url":"/?file=../../etc/passwd"}]}`
)

func TestSIEMSignalsList(t *testing.T) {
	out, got, err := runSIEM(t, output.FormatTable, 200, `{"signals":[`+siemSignal+`],"total":4}`,
		"signals", "list", "--severity", "critical,high", "--status", "open", "--start", "-2h", "--limit", "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].path != "GET "+siemPath+"signals" {
		t.Fatalf("requests = %+v", got)
	}
	q := got[0].query
	if q.Get("severity") != "critical,high" || q.Get("status") != "open" || q.Get("limit") != "1" || len(q.Get("from")) != 13 {
		t.Errorf("query = %v", q)
	}
	if q.Has("entity") || q.Has("rule") || q.Has("search") {
		t.Errorf("an unset filter was sent: %v", q)
	}
	for _, want := range []string{"s1", "critical", "Path traversal on shop.example.com", "Showing 1 of 4", "--offset 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q:\n%s", want, out)
		}
	}
}

func TestSIEMSignalsListWithNoSignals(t *testing.T) {
	out, _, err := runSIEM(t, output.FormatJSON, 200, `{"signals":null,"total":0}`, "signals", "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "[]" {
		t.Errorf("got %q, want []", out)
	}
}

func TestSIEMRefusesBadInputBeforeTheRequest(t *testing.T) {
	for _, args := range [][]string{
		{"signals", "list", "--severity", "urgent"},
		{"signals", "list", "--status", "new"},
		{"signals", "list", "--limit", "500"},
		{"signals", "list", "--start", "someday"},
		{"signals", "close", "s1"},
		{"signals", "close", "s1", "--reason", "bored"},
		{"signals", "ack"},
		{"signals", "assign", "s1"},
	} {
		_, got, err := runSIEM(t, output.FormatTable, 200, `{}`, args...)
		if err == nil || len(got) != 0 {
			t.Errorf("%v: err = %v, requests = %d", args, err, len(got))
		}
	}
}

func TestSIEMSignalsGetPrintsTheEvidence(t *testing.T) {
	out, got, err := runSIEM(t, output.FormatJSON, 200, siemSignal, "signals", "get", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].path != "GET "+siemPath+"signals/s1" || !strings.Contains(out, "etc/passwd") {
		t.Errorf("path = %s, output:\n%s", got[0].path, out)
	}
}

func TestSIEMSignalsTriage(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want map[string]any
	}{
		"ack": {[]string{"ack", "s1", "s2"}, map[string]any{"ids": []any{"s1", "s2"}, "status": "acknowledged"}},
		"close": {[]string{"close", "s1", "--reason", "expected", "--note", "Test"},
			map[string]any{"ids": []any{"s1"}, "status": "closed", "closeReason": "expected", "note": "Test"}},
		"reopen":   {[]string{"reopen", "s1"}, map[string]any{"ids": []any{"s1"}, "status": "open"}},
		"assign":   {[]string{"assign", "s1", "--to", "ana@example.com"}, map[string]any{"ids": []any{"s1"}, "assignee": "ana@example.com"}},
		"unassign": {[]string{"assign", "s1", "--to", ""}, map[string]any{"ids": []any{"s1"}, "assignee": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			out, got, err := runSIEM(t, output.FormatTable, 200, `{"updated":1,"skipped":1}`, append([]string{"signals"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			if got[0].path != "POST "+siemPath+"signals/update" || !reflect.DeepEqual(got[0].body, tc.want) {
				t.Errorf("%s body = %v", got[0].path, got[0].body)
			}
			if !strings.Contains(out, "Updated 1") || !strings.Contains(out, "Skipped 1") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

func TestSIEMRulesListAndServerError(t *testing.T) {
	out, _, err := runSIEM(t, output.FormatTable, 200,
		`{"rules":[{"id":"web-path-traversal","name":"Path traversal attempt","severity":"high","enabled":true,"builtIn":true}]}`,
		"rules", "list")
	if err != nil || !strings.Contains(out, "web-path-traversal") {
		t.Errorf("err = %v, output:\n%s", err, out)
	}
	_, _, err = runSIEM(t, output.FormatTable, 403, `{"errors":[{"message":"SIEM is not enabled"}]}`, "rules", "list")
	if err == nil || !strings.Contains(err.Error(), "SIEM is not enabled") {
		t.Errorf("err = %v", err)
	}
}
