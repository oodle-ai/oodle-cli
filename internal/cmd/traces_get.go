package cmd

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/oodle-ai/oodle-cli/internal/api"
	"github.com/oodle-ai/oodle-cli/internal/client"
)

const (
	// maxBatchTraces is the most trace IDs that the API takes in one request.
	maxBatchTraces = 200
	// singleTraceReads is how many single reads run at once on a server that
	// cannot read many traces in one request.
	singleTraceReads = 4
	// maxIdleBatches is how many requests in a row can return no trace
	// before the command stops asking for the deferred ones.
	maxIdleBatches = 5
)

// batchIdleWait is the wait after a request that returned no trace. It is a
// variable so that tests do not wait.
var batchIdleWait = 2 * time.Second

func newTracesGetCmd() *cobra.Command {
	var (
		startStr string
		endStr   string
		file     string
	)
	cmd := &cobra.Command{
		Use:   "get <trace_id> [<trace_id>...]",
		Short: "Get one or more traces by ID",
		Long: `Get one or more traces by ID. --start and --end are required and must include
the start time of each trace.

Give many IDs in one command: traces that are near in time are read together,
which is much faster than one command for each trace. --file reads IDs from a
file, one on each line, or from standard input with '-'. An ID can have its
start time, as <trace_id>:<epoch seconds in hexadecimal>, which makes the read
faster.

The JSON output for many traces has the form of the output for one trace, with
all the traces in "data". If a trace is not returned, the command prints the
other traces, names each missing trace and the reason on standard error, and
fails.`,
		Example: `  oodle traces get 4bf92f3577b34da6a3ce929d0e0e4736 --start -1h --end now -o json
  oodle traces get --file trace_ids.txt --start -1h --end now -o json`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && file == "" {
				return fmt.Errorf("missing required argument(s). Usage: %s", cmd.UseLine())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c := getClient(cmd)
			instance := getInstance(cmd)

			start, end, err := parseTraceRange(startStr, endStr)
			if err != nil {
				return err
			}
			ids := args
			if file != "" {
				fromFile, err := readTraceIDs(file, cmd.InOrStdin())
				if err != nil {
					return err
				}
				ids = append(slices.Clone(args), fromFile...)
			}
			ids = uniqueStrings(ids)
			if len(ids) == 0 {
				return fmt.Errorf("no trace IDs in %s", file)
			}
			if len(ids) > 1 {
				return getManyTraces(cmd, ids, start, end)
			}

			params := &client.GetTracesByIdParams{
				Start: start,
				End:   end,
			}
			resp, err := c.Inner.GetTracesByIdWithResponse(cmd.Context(), instance, ids[0], params)
			if err != nil {
				return fmt.Errorf("API request failed: %w", err)
			}
			if resp.StatusCode() >= 300 {
				return api.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if resp.JSON200 == nil {
				return fmt.Errorf("unexpected empty response")
			}
			return printBodyOrTable(cmd, resp.Body, traceRows(resp.JSON200), traceColumns)
		},
	}
	cmd.Flags().StringVar(&startStr, "start", "", traceStartHelp)
	cmd.Flags().StringVar(&endStr, "end", "", "End of the time range (relative like -1h, 'now', RFC3339, or epoch s/ms/µs/ns)")
	cmd.Flags().StringVarP(&file, "file", "f", "", "File with trace IDs, one on each line ('-' for standard input)")
	_ = cmd.MarkFlagRequired("start")
	_ = cmd.MarkFlagRequired("end")
	return cmd
}

// readTraceIDs reads one trace ID from each line of path, or of stdin when
// path is "-". Empty lines are skipped.
func readTraceIDs(path string, stdin io.Reader) ([]string, error) {
	in := stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("reading trace IDs: %w", err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	var ids []string
	lines := bufio.NewScanner(in)
	for lines.Scan() {
		id := strings.TrimSpace(lines.Text())
		if id == "" {
			continue
		}
		// A JSON file or a CSV file would otherwise send each line as an ID,
		// and each would come back as not found.
		if strings.ContainsAny(id, " \t,\"{}[]") {
			return nil, fmt.Errorf("reading trace IDs from %s: %q is not a trace ID; put one ID on each line", path, id)
		}
		ids = append(ids, id)
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("reading trace IDs from %s: %w", path, err)
	}
	return ids, nil
}

// uniqueStrings removes repeated values and keeps the order.
func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// rawTraces is a traces response whose traces keep the fields that the
// generated types do not know.
type rawTraces struct {
	Data      []json.RawMessage `json:"data"`
	Limit     int               `json:"limit"`
	Offset    int               `json:"offset"`
	Total     int               `json:"total"`
	Truncated bool              `json:"truncated,omitempty"`
	Errors    string            `json:"errors,omitempty"`
}

// traceResult is the answer for one trace ID: its traces, or why there are
// none.
type traceResult struct {
	traces  *rawTraces
	problem string
}

// traceBatchBody is the batch response, with the traces as raw JSON.
type traceBatchBody struct {
	Results []struct {
		TraceID  string     `json:"traceID"`
		Status   string     `json:"status"`
		Error    string     `json:"error"`
		Response *rawTraces `json:"response"`
	} `json:"results"`
}

// errNoBatchRead reports a server that has no endpoint for many traces.
var errNoBatchRead = errors.New("the server cannot read many traces in one request")

func getManyTraces(cmd *cobra.Command, ids []string, start, end int64) error {
	c, instance := getClient(cmd), getInstance(cmd)
	results := make(map[string]traceResult, len(ids))
	err := readTraceBatches(cmd.Context(), c, instance, ids, start, end, results)
	if errors.Is(err, errNoBatchRead) {
		err = readSingleTraces(cmd.Context(), c, instance, ids, start, end, results)
	}
	if err != nil {
		if len(results) == 0 {
			return err
		}
		// Print what was read. The traces that were not are named below.
		for _, id := range ids {
			if _, ok := results[id]; !ok {
				results[id] = traceResult{problem: problemOf(err)}
			}
		}
	}

	out := rawTraces{Data: []json.RawMessage{}}
	var problems []string
	for _, id := range ids {
		r := results[id]
		if r.traces == nil {
			problems = append(problems, id+": "+r.problem)
			continue
		}
		out.Data = append(out.Data, r.traces.Data...)
		if r.traces.Truncated {
			out.Truncated = true
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Trace %s is incomplete: it is larger than the server returns.\n", id)
		}
		if r.traces.Errors != "" {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Trace %s: %s\n", id, r.traces.Errors)
		}
	}
	out.Total = len(out.Data)
	out.Errors = strings.Join(problems, "\n")

	body, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("encoding traces: %w", err)
	}
	var typed client.TracesResponse
	if err := json.Unmarshal(body, &typed); err != nil {
		return fmt.Errorf("parsing response: %w", err)
	}
	if err := printBodyOrTable(cmd, body, traceRows(&typed), traceColumns); err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d of %d traces were not returned:\n%s", len(problems), len(ids), out.Errors)
	}
	return nil
}

// traceIDStart is the start time in an ID of the form <id>:<hex seconds>, or
// 0 when it has none.
func traceIDStart(id string) int64 {
	i := strings.LastIndexByte(id, ':')
	if i < 0 {
		return 0
	}
	sec, err := strconv.ParseInt(id[i+1:], 16, 64)
	if err != nil {
		return 0
	}
	return sec
}

// readTraceBatches reads ids with the batch endpoint and puts an answer for
// each in results. On an error, the IDs with no answer are not in results.
func readTraceBatches(
	ctx context.Context, c *api.Client, instance string, ids []string,
	start, end int64, results map[string]traceResult,
) error {
	// The server reads traces that are near in time together, so put them in
	// the same request.
	pending := slices.Clone(ids)
	slices.SortStableFunc(pending, func(a, b string) int {
		return cmp.Compare(traceIDStart(a), traceIDStart(b))
	})
	idle := 0
	for len(pending) > 0 {
		batch := pending[:min(len(pending), maxBatchTraces)]
		// The request only reads, so it is safe to send again.
		resp, respBody, err := readResponse(c.Inner.BatchGetTraces(api.WithSafeRetry(ctx), instance, client.TracesBatchRequest{
			TraceIDs: &batch,
			Start:    &start,
			End:      &end,
		}))
		if err != nil {
			return err
		}
		// The endpoint gives a missing trace a status in a 200 response, so
		// these codes always mean that the endpoint does not exist.
		if s := resp.StatusCode; s == http.StatusNotFound || s == http.StatusMethodNotAllowed {
			return errNoBatchRead
		}
		if resp.StatusCode >= 300 {
			return api.CheckResponse(resp, respBody)
		}
		var body traceBatchBody
		if err := json.Unmarshal(respBody, &body); err != nil {
			return fmt.Errorf("parsing response: %w", err)
		}

		answers := make(map[string]traceResult, len(batch))
		deferred := make(map[string]string)
		for _, r := range body.Results {
			switch {
			case r.Status == "found" && r.Response != nil:
				answers[r.TraceID] = traceResult{traces: r.Response}
			case r.Status == "deferred":
				deferred[r.TraceID] = r.Error
			default:
				answers[r.TraceID] = traceResult{problem: traceProblem(r.Status, r.Error)}
			}
		}
		if len(answers) == 0 {
			idle++
		} else {
			idle = 0
		}
		var again []string
		for _, id := range batch {
			answer, ok := answers[id]
			reason, isDeferred := deferred[id]
			switch {
			case ok:
				results[id] = answer
			case isDeferred && idle < maxIdleBatches:
				again = append(again, id)
			case isDeferred:
				results[id] = traceResult{problem: traceProblem("deferred", reason)}
			default:
				results[id] = traceResult{problem: "the server returned no answer for this trace"}
			}
		}
		pending = append(again, pending[len(batch):]...)
		if idle > 0 && len(again) > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(batchIdleWait):
			}
		}
	}
	return nil
}

// problemOf is the text of err without the prefix that an API error has.
func problemOf(err error) string {
	return strings.TrimPrefix(err.Error(), "Error: ")
}

// readResponse reads the body of a response. The generated ...WithResponse
// methods also decode it, and that hides the status of an error whose body is
// not JSON, such as the 404 of a path that the server does not have.
func readResponse(resp *http.Response, err error) (*http.Response, []byte, error) {
	if err != nil {
		return nil, nil, fmt.Errorf("API request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("API request failed: %w", err)
	}
	return resp, body, nil
}

func traceProblem(status, message string) string {
	if status == "not_found" {
		return "not found in the time range"
	}
	if message == "" {
		return status
	}
	return message
}

// readSingleTraces reads each trace with its own request, for a server that
// has no batch endpoint.
func readSingleTraces(
	ctx context.Context, c *api.Client, instance string, ids []string,
	start, end int64, results map[string]traceResult,
) error {
	unread := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		_, ok := results[id]
		return ok
	})
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		work = make(chan string)
	)
	for range min(singleTraceReads, len(unread)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				result, err := readSingleTrace(ctx, c, instance, id, start, end)
				if err != nil {
					cancel(err)
					continue
				}
				mu.Lock()
				results[id] = result
				mu.Unlock()
			}
		}()
	}
feed:
	for _, id := range unread {
		select {
		case work <- id:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}

// readSingleTrace returns an error only for a failure that every other trace
// would have too.
func readSingleTrace(
	ctx context.Context, c *api.Client, instance, id string, start, end int64,
) (traceResult, error) {
	resp, body, err := readResponse(c.Inner.GetTracesById(ctx, instance, id, &client.GetTracesByIdParams{
		Start: start,
		End:   end,
	}))
	if ctx.Err() != nil {
		return traceResult{}, context.Cause(ctx)
	}
	if err != nil {
		return traceResult{problem: err.Error()}, nil
	}
	switch s := resp.StatusCode; {
	case s == http.StatusNotFound:
		return traceResult{problem: traceProblem("not_found", "")}, nil
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return traceResult{}, api.CheckResponse(resp, body)
	case s >= 300:
		return traceResult{problem: problemOf(api.CheckResponse(resp, body))}, nil
	}
	var traces rawTraces
	if err := json.Unmarshal(body, &traces); err != nil {
		return traceResult{problem: fmt.Sprintf("parsing response: %v", err)}, nil
	}
	if len(traces.Data) == 0 {
		return traceResult{problem: traceProblem("not_found", "")}, nil
	}
	return traceResult{traces: &traces}, nil
}
