package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestBuildRetryWorkflow(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/retry-build.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(data)
	_, script, ok := strings.Cut(workflow, "        run: |\n")
	if !ok || !strings.Contains(workflow, "github.event.workflow_run.conclusion == 'failure' && github.event.workflow_run.run_attempt < 3") || strings.Contains(workflow, "uses:") {
		t.Fatal("retry must be bounded and must not run checked-out code")
	}
	// Run the actual selector with only a local Actions API stub.
	const stub = `
gh() {
 case "$*" in
 "api repos/test/repo/actions/runs/50") echo "$RUN" ;;
 "api repos/test/repo/actions/runs/50/jobs?filter=all&per_page=100") echo "$JOBS" ;;
 "api --method POST repos/test/repo/actions/jobs/42/rerun") echo retried ;;
 *) echo "unexpected request $*" >&2; exit 1 ;;
 esac
}
`
	const noRunner = `{"name":"test (macos-15-intel)","id":42,"run_attempt":1,"conclusion":"cancelled","runner_name":"","steps":[]}`
	const run = `{"run_attempt":2,"conclusion":"failure","path":".github/workflows/ci.yml"}`
	failed := func(step string) string {
		return `{"id":42,"conclusion":"failure","steps":[{"name":"` + step + `","conclusion":"failure"}]}`
	}
	for _, tc := range []struct {
		name, run, jobs string
		retry           bool
	}{
		{"runner unavailable", run, `{"id":41,"conclusion":"success"},` + noRunner, true},
		{"second matrix failure", run, `{"name":"test (linux)","id":40,"run_attempt":1,"conclusion":"failure","steps":[{"name":"Set up job","conclusion":"failure"}]},
 {"name":"test (linux)","id":43,"run_attempt":2,"conclusion":"success"},` + noRunner, true},
		{"recovered", run, noRunner + `,{"name":"test (macos-15-intel)","id":44,"run_attempt":2,"conclusion":"success"}`, false},
		{"setup", run, failed("Run actions/setup-go@abc"), true},
		{"build", run, failed("Build the server"), true},
		{"test", run, failed("Test"), false},
		{"security", run, failed("Scan dependencies and code"), false},
		{"publish", run, failed("Build and publish with GoReleaser"), false},
		{"cancelled", strings.Replace(run, "failure", "cancelled", 1), noRunner, false},
		{"stale", strings.Replace(run, "2", "3", 1), noRunner, false},
		{"other workflow", strings.Replace(run, "ci.yml", "other.yml", 1), noRunner, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-c", stub+script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_REPOSITORY=test/repo", "RUN_ID=50", "ATTEMPT=2", "RUN=" + tc.run, "JOBS={\"jobs\":[" + tc.jobs + "]}"}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), "retried") != tc.retry {
				t.Fatalf("retry=%t, err=%v, output=%s", tc.retry, err, out)
			}
		})
	}
}
