package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oodle-ai/oodle-cli/internal/client"
	"github.com/oodle-ai/oodle-cli/internal/output"
)

// TestNotificationPoliciesCreateWithRoutes checks that a YAML policy with
// nested routes reaches the API as the same JSON, and that the typed
// client reads the routes in the answer.
func TestNotificationPoliciesCreateWithRoutes(t *testing.T) {
	const policyYAML = `name: teams
notifiers:
  critical: ["00000000-0000-0000-0000-000000000001"]
routes:
  - matchers:
      - {type: 0, name: team, value: core}
    notifiers:
      any: ["00000000-0000-0000-0000-000000000002"]
    continue: true
    repeat_interval: 4h
    routes:
      - matchers:
          - {type: 2, name: monitoring_id, value: "slo-.*"}
        group_by: [alertname, slo_id]
`
	const wantBody = `{
		"name": "teams",
		"notifiers": {"critical": ["00000000-0000-0000-0000-000000000001"]},
		"routes": [{
			"matchers": [{"type": 0, "name": "team", "value": "core"}],
			"notifiers": {"any": ["00000000-0000-0000-0000-000000000002"]},
			"continue": true,
			"repeat_interval": "4h",
			"routes": [{
				"matchers": [{"type": 2, "name": "monitoring_id", "value": "slo-.*"}],
				"group_by": ["alertname", "slo_id"]
			}]
		}]
	}`
	file := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(file, []byte(policyYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	answer := `{"id":"00000000-0000-0000-0000-0000000000aa",` + wantBody[1:]
	srv, gotBody, gotPath := logMetricsServer(t, answer)
	out, err := runLogMetricsCmd(t, srv.URL, newNotificationPoliciesCreateCmd(), output.FormatJSON, "-f", file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *gotPath != "POST /v1/api/instance/inst/notification-policies" {
		t.Errorf("request = %s", *gotPath)
	}
	if !jsonEqual(t, *gotBody, []byte(wantBody)) {
		t.Errorf("sent body = %s", *gotBody)
	}

	var printed []client.NotificationPolicy
	if err := json.Unmarshal([]byte(out), &printed); err != nil {
		var one client.NotificationPolicy
		if err := json.Unmarshal([]byte(out), &one); err != nil {
			t.Fatalf("output is not a policy: %v: %s", err, out)
		}
		printed = []client.NotificationPolicy{one}
	}
	routes := printed[0].Routes
	if routes == nil || len(*routes) != 1 || (*routes)[0].Routes == nil ||
		(*(*routes)[0].Routes)[0].GroupBy == nil || len(*(*(*routes)[0].Routes)[0].GroupBy) != 2 {
		t.Errorf("routes not read back: %s", out)
	}
}
