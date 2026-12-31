package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/output"
)

const batchGetPath = "/v1/api/instance/inst/traces/traces/batch_get"

// traceServer has the traces of a test. Its zero value has a batch endpoint
// and every trace.
type traceServer struct {
	// noBatch is the status of a batch request on a server without the
	// endpoint.
	noBatch int
	// batchStatus answers a batch request with an error.
	batchStatus int
	// status gives the batch status of a trace; "" is found.
	status func(request int, id string) string
	// singleStatus gives the HTTP status of a single read; 0 is 200.
	singleStatus func(id string) int

	mu        sync.Mutex
	batches   [][]string
	singles   []string
	active    int
	maxActive int
}

func traceJSON(id string) string {
	id, _, _ = strings.Cut(id, ":")
	return fmt.Sprintf(`{"data":[{"traceID":%q,"processes":{},"spans":[],"future_field":1}],"limit":0,"offset":0,"total":1}`, id)
}

func (s *traceServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == batchGetPath {
			s.serveBatch(t, w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/v1/api/instance/inst/traces/traces/")
		s.mu.Lock()
		s.singles = append(s.singles, id)
		s.active++
		s.maxActive = max(s.maxActive, s.active)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.active--
			s.mu.Unlock()
		}()
		if s.singleStatus != nil {
			if code := s.singleStatus(id); code != 0 {
				w.WriteHeader(code)
				_, _ = fmt.Fprint(w, `{"errors":[{"message":"no such luck"}]}`)
				return
			}
		}
		_, _ = fmt.Fprint(w, traceJSON(id))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (s *traceServer) serveBatch(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if s.noBatch != 0 {
		// A router answers a path it does not have with plain text.
		w.WriteHeader(s.noBatch)
		_, _ = fmt.Fprintln(w, "404 page not found")
		return
	}
	var req struct {
		TraceIDs   []string `json:"traceIDs"`
		Start, End int64
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Errorf("decoding the batch request: %v", err)
	}
	if req.Start == 0 || req.End <= req.Start {
		t.Errorf("batch range = %d to %d", req.Start, req.End)
	}
	s.mu.Lock()
	s.batches = append(s.batches, req.TraceIDs)
	n := len(s.batches)
	s.mu.Unlock()
	if s.batchStatus != 0 {
		w.WriteHeader(s.batchStatus)
		_, _ = fmt.Fprint(w, `{"errors":[{"message":"no such luck"}]}`)
		return
	}
	var results []string
	for _, id := range req.TraceIDs {
		status := ""
		if s.status != nil {
			status = s.status(n, id)
		}
		if status == "" {
			results = append(results, fmt.Sprintf(`{"traceID":%q,"status":"found","response":%s}`, id, traceJSON(id)))
			continue
		}
		results = append(results, fmt.Sprintf(`{"traceID":%q,"status":%q,"error":"because"}`, id, status))
	}
	_, _ = fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(results, ","))
}

func runTracesGet(t *testing.T, url string, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	cmd.SetErr(&strings.Builder{})
	return runLogMetricsCmd(t, url, cmd, output.FormatJSON, append(args, "--start", "-1h", "--end", "now")...)
}

func outputTraceIDs(t *testing.T, out string) []string {
	t.Helper()
	var body struct {
		Data []struct {
			TraceID string `json:"traceID"`
			Future  int    `json:"future_field"`
		} `json:"data"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("parsing %q: %v", out, err)
	}
	var ids []string
	for _, d := range body.Data {
		if d.Future != 1 {
			t.Errorf("trace %s lost an unknown field", d.TraceID)
		}
		ids = append(ids, d.TraceID)
	}
	if body.Total != len(ids) {
		t.Errorf("total = %d, want %d", body.Total, len(ids))
	}
	return ids
}

func wantStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestTracesGet_OneIDKeepsTheSingleReadAndItsOutput(t *testing.T) {
	for _, args := range [][]string{{"a"}, {"a", "a"}} {
		s := &traceServer{}
		out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), args...)
		if err != nil {
			t.Fatal(err)
		}
		want := `{
  "data": [
    {
      "traceID": "a",
      "processes": {},
      "spans": [],
      "future_field": 1
    }
  ],
  "limit": 0,
  "offset": 0,
  "total": 1
}
`
		if out != want {
			t.Errorf("output changed:\n got: %s\nwant: %s", out, want)
		}
		wantStrings(t, "single reads", s.singles, []string{"a"})
		if len(s.batches) != 0 {
			t.Errorf("unexpected batch requests: %v", s.batches)
		}
	}
}

func TestTracesGet_ManyIDsAreOneRequest(t *testing.T) {
	s := &traceServer{}
	out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "c:3", "a:1", "b:2", "a:1")
	if err != nil {
		t.Fatal(err)
	}
	wantStrings(t, "output", outputTraceIDs(t, out), []string{"c", "a", "b"})
	if len(s.batches) != 1 || len(s.singles) != 0 {
		t.Fatalf("batches = %v, single reads = %v", s.batches, s.singles)
	}
	wantStrings(t, "request", s.batches[0], []string{"a:1", "b:2", "c:3"})
}

func TestTracesGet_ManyIDsAreDividedByTime(t *testing.T) {
	var ids []string
	for i := range 450 {
		ids = append(ids, fmt.Sprintf("t%d:%x", i, 1000-i))
	}
	s := &traceServer{}
	out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), ids...)
	if err != nil {
		t.Fatal(err)
	}
	if got := outputTraceIDs(t, out); len(got) != 450 || got[0] != "t0" || got[449] != "t449" {
		t.Errorf("output has %d traces", len(got))
	}
	var sizes []string
	for _, b := range s.batches {
		sizes = append(sizes, fmt.Sprint(len(b)))
	}
	wantStrings(t, "request sizes", sizes, []string{"200", "200", "50"})
	if s.batches[0][0] != "t449:"+fmt.Sprintf("%x", 1000-449) {
		t.Errorf("first ID = %s, want the earliest trace", s.batches[0][0])
	}
}

func TestTracesGet_ReadsIDsFromAFileOrStdin(t *testing.T) {
	const list = "a:1\n\n  b:2 \r\nc:3"
	s := &traceServer{}
	url := s.start(t)
	out, err := runTracesGet(t, url, newTracesGetCmd(), "z:0", "-f", writeTempFile(t, "ids.txt", list))
	if err != nil {
		t.Fatal(err)
	}
	wantStrings(t, "from a file", outputTraceIDs(t, out), []string{"z", "a", "b", "c"})

	cmd := newTracesGetCmd()
	cmd.SetIn(strings.NewReader(list))
	if out, err = runTracesGet(t, url, cmd, "--file", "-"); err != nil {
		t.Fatal(err)
	}
	wantStrings(t, "from stdin", outputTraceIDs(t, out), []string{"a", "b", "c"})
}

func TestTracesGet_RefusesABadIDFile(t *testing.T) {
	for name, tt := range map[string]struct{ list, want string }{
		"empty": {"\n", "no trace IDs"},
		"JSON":  {`["a", "b"]`, "one ID on each line"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &traceServer{}
			_, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "-f", writeTempFile(t, "ids", tt.list))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
			if len(s.batches)+len(s.singles) != 0 {
				t.Error("a request was sent")
			}
		})
	}
	cmd := newTracesGetCmd()
	if err := cmd.Args(cmd, nil); err == nil {
		t.Error("no ID and no file must be an error")
	}
}

func TestTracesGet_AsksAgainForDeferredTraces(t *testing.T) {
	s := &traceServer{status: func(request int, id string) string {
		if request == 1 && id != "a" {
			return "deferred"
		}
		return ""
	}}
	out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "a", "b", "c")
	if err != nil {
		t.Fatal(err)
	}
	wantStrings(t, "output", outputTraceIDs(t, out), []string{"a", "b", "c"})
	if len(s.batches) != 2 {
		t.Fatalf("batches = %v", s.batches)
	}
	wantStrings(t, "second request", s.batches[1], []string{"b", "c"})
}

func TestTracesGet_StopsWhenTheServerOnlyDefers(t *testing.T) {
	old := batchIdleWait
	batchIdleWait = 0
	t.Cleanup(func() { batchIdleWait = old })
	s := &traceServer{status: func(int, string) string { return "deferred" }}
	_, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "a", "b")
	if err == nil || !strings.Contains(err.Error(), "2 of 2 traces") {
		t.Errorf("error = %v", err)
	}
	if len(s.batches) != maxIdleBatches {
		t.Errorf("requests = %d, want %d", len(s.batches), maxIdleBatches)
	}
}

func TestTracesGet_PrintsTheRestAndFailsWhenATraceIsMissing(t *testing.T) {
	status := map[string]string{"b": "not_found", "c": "too_large"}
	s := &traceServer{status: func(_ int, id string) string { return status[id] }}
	out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "a", "b", "c", "d")
	wantStrings(t, "output", outputTraceIDs(t, out), []string{"a", "d"})
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"2 of 4 traces", "b: not found", "c: because"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if len(s.singles) != 0 {
		t.Errorf("a missing trace must not start single reads: %v", s.singles)
	}
}

func TestTracesGet_FallsBackWhenTheServerHasNoBatchEndpoint(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var ids []string
			for i := range 30 {
				ids = append(ids, fmt.Sprintf("t%d", i))
			}
			s := &traceServer{noBatch: code, singleStatus: func(id string) int {
				switch id {
				case "t3":
					return http.StatusNotFound
				case "t5":
					return http.StatusBadRequest
				}
				return 0
			}}
			out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), ids...)
			want := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "t3" || id == "t5" })
			wantStrings(t, "output", outputTraceIDs(t, out), want)
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range []string{"2 of 30 traces", "t3: not found", "t5: no such luck"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if len(s.singles) != 30 || s.maxActive > singleTraceReads {
				t.Errorf("%d single reads, %d at once", len(s.singles), s.maxActive)
			}
		})
	}
}

func TestTracesGet_FallbackStopsWhenAccessIsRefused(t *testing.T) {
	s := &traceServer{noBatch: http.StatusMethodNotAllowed, singleStatus: func(string) int { return http.StatusForbidden }}
	var ids []string
	for i := range 50 {
		ids = append(ids, fmt.Sprintf("t%d", i))
	}
	out, err := runTracesGet(t, s.start(t), newTracesGetCmd(), ids...)
	if err == nil || !strings.Contains(err.Error(), "no such luck") || out != "" {
		t.Errorf("output = %q, error = %v", out, err)
	}
	// The server can still have a request that the command gave up.
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.singles) > 2*singleTraceReads {
		t.Errorf("%d requests after access was refused", len(s.singles))
	}
}

func TestTracesGet_AFailedBatchIsNotAMissingEndpoint(t *testing.T) {
	s := &traceServer{batchStatus: http.StatusBadRequest}
	_, err := runTracesGet(t, s.start(t), newTracesGetCmd(), "a", "b")
	if err == nil || !strings.Contains(err.Error(), "no such luck") {
		t.Errorf("error = %v", err)
	}
	if len(s.singles) != 0 {
		t.Errorf("unexpected single reads: %v", s.singles)
	}
}
