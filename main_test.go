package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Run the real entry point in a child process so we can check os.Exit and
// both output streams without installing anything or building a second binary.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "run-cli" {
		main()
		return
	}
	os.Exit(m.Run())
}

type step struct {
	method, path string
	body         map[string]any
	status       int
	reply        string
}

// A fresh script per test lets us change one reply or stop at a failed call.
func workflow() []step {
	return []step{
		{"POST", "saved-queries", map[string]any{
			"name": "Order count", "sql": "SELECT COUNT(*) AS total FROM orders",
		}, 201, `{"id":"q1","sqlDigest":"draft-digest"}`},
		{"POST", "saved-queries/q1/verify", map[string]any{
			"expectedSqlDigest": "draft-digest",
		}, 200, `{"id":"q1","verificationStatus":"verified","sqlDigest":"draft-digest"}`},
		{"POST", "saved-queries/q1/run", map[string]any{
			"expectedSqlDigest": "draft-digest", "requireVerified": true,
		}, 200, `{"id":"q1","rows":[{"total":124}]}`},
		{"POST", "alerts", map[string]any{
			"name": "Over 100 orders", "targetType": "verified_query", "savedQueryId": "q1",
			"endpointId": "test-endpoint", "schedule": "daily", "conditionType": "threshold_gt",
			"valueColumn": "total", "thresholdValue": 100.0,
		}, 201, `{"id":"a1","status":"active"}`},
		{"POST", "alerts/a1/evaluate", map[string]any{"dryRun": true},
			200, `{"ruleId":"a1","status":"dry_run","matched":true}`},
		{"PATCH", "alerts/a1", map[string]any{"status": "paused"},
			200, `{"id":"a1","status":"paused"}`},
	}
}

func runCLI(t *testing.T, steps []step, endpoint string, wantExit int) (string, string) {
	t.Helper()
	const mockKey = "test-only"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) {
			t.Errorf("unexpected request: %s %s", r.Method, r.RequestURI)
			http.Error(w, "unexpected request", 500)
			return
		}
		want := steps[i]
		if r.Method != want.method || r.RequestURI != "/v1/akuma/sources/shop/"+want.path {
			t.Errorf("step %d: got %s %s, want %s %s", i, r.Method, r.RequestURI, want.method, want.path)
		}
		if r.Header.Get("Authorization") != "Bearer "+mockKey {
			t.Error("missing test authorization")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want.body) {
			t.Errorf("%s: got %v, want %v (decode error %v)", want.path, body, want.body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		fmt.Fprint(w, want.reply)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "run-cli")
	cmd.Env = []string{
		"KAIZEN_API_KEY=" + mockKey, "KAIZEN_SOURCE_ID=shop",
		"KAIZEN_API_BASE_URL=" + server.URL, "WEBHOOK_ENDPOINT_ID=" + endpoint,
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit {
		t.Fatalf("expected exit %d, got %v\n%s%s", wantExit, err, out.String(), errOut.String())
	}
	if got := int(calls.Load()); got != len(steps) {
		t.Fatalf("got %d calls, want %d: %s", got, len(steps), errOut.String())
	}
	return out.String(), errOut.String()
}

func TestVerifiedReportWithoutAlert(t *testing.T) {
	out, stderr := runCLI(t, workflow()[:3], "", 0)
	if !strings.Contains(out, "Saved query q1") || !strings.Contains(out, "Verified report [map[total:124]]") || stderr != "" {
		t.Fatalf("unexpected report: %s%s", out, stderr)
	}
}

func TestMissingDigestStopsBeforeVerification(t *testing.T) {
	steps := workflow()[:1]
	steps[0].reply = `{"id":"q1"}`
	_, stderr := runCLI(t, steps, "test-endpoint", 1)
	if !strings.Contains(stderr, "missing SQL digest") {
		t.Fatal(stderr)
	}
}

func TestSQLChanged(t *testing.T) {
	for i, stage := range []string{"verify", "run"} {
		t.Run(stage, func(t *testing.T) {
			steps := workflow()[:i+2]
			steps[i+1].status = 409
			steps[i+1].reply = `{"code":"sql_changed","error":"Draft changed"}`
			out, stderr := runCLI(t, steps, "test-endpoint", 1)
			if !strings.Contains(stderr, "sql_changed. Review the new SQL") || strings.Contains(out, "Verified report") {
				t.Fatalf("unexpected conflict result: %s%s", out, stderr)
			}
		})
	}
}

func TestDailyAlertDryRunAndPause(t *testing.T) {
	out, stderr := runCLI(t, workflow(), "test-endpoint", 0)
	if !strings.Contains(out, "Scheduled alert a1") || !strings.Contains(out, "Evaluation dry_run matched true") || stderr != "" {
		t.Fatalf("unexpected alert result: %s%s", out, stderr)
	}
}

func TestPauseStillRunsAfterEvaluationFailure(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		reply, message string
	}{
		{"HTTP error", 500, `{"error":"Evaluation failed"}`, "Evaluation failed"},
		{"unexpected delivery", 200, `{"status":"delivered"}`, "unexpected evaluation status delivered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := workflow()
			steps[4].status, steps[4].reply = tc.status, tc.reply
			_, stderr := runCLI(t, steps, "test-endpoint", 1)
			if !strings.Contains(stderr, tc.message) || strings.Contains(stderr, "Check the alert now") {
				t.Fatal(stderr)
			}
		})
	}
}

func TestUnconfirmedPauseWarnsAboutLiveSchedule(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		reply, message string
	}{
		{"HTTP error", 503, `{"error":"Pause failed"}`, "Pause failed"},
		{"still active", 200, `{"id":"a1","status":"active"}`, "pause not confirmed"},
		{"wrong alert", 200, `{"id":"a2","status":"paused"}`, "pause not confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := workflow()
			steps[5].status, steps[5].reply = tc.status, tc.reply
			_, stderr := runCLI(t, steps, "test-endpoint", 1)
			if !strings.Contains(stderr, tc.message) || !strings.Contains(stderr, "may still send scheduled webhooks") {
				t.Fatal(stderr)
			}
		})
	}
}
