package scheduler

import (
	"context"
	"testing"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
)

// A run with nothing to do is quiet; one that did something says so. Both
// carry the task's name and one run id on every line.
func TestRun_QuietUnlessItDidSomething(t *testing.T) {
	for name, tc := range map[string]struct {
		fn    func(context.Context)
		level string
	}{
		"nothing to do": {func(ctx context.Context) { Report(ctx, false, "changed", 0) }, "DEBUG"},
		"said nothing":  {func(context.Context) {}, "DEBUG"},
		"did something": {func(ctx context.Context) { Report(ctx, true, "changed", 3) }, "INFO"},
		"failed":        {func(ctx context.Context) { Report(ctx, true); Fail(ctx) }, "DEBUG"}, // the job logs its own error
	} {
		t.Run(name, func(t *testing.T) {
			logger, logs := beaconlog.New(beaconlog.Config{Service: "pilot", Level: "debug"})
			New(logger).run(context.Background(), Job{Name: "tidy", Fn: tc.fn})

			got := logs.Buffer.Entries()
			if len(got) != 2 || got[0].Message != "task started" || got[1].Message != "task finished" {
				t.Fatalf("lines: %+v", got)
			}
			if got[0].Level != "DEBUG" || got[1].Level != tc.level {
				t.Errorf("levels %s, %s; want DEBUG, %s", got[0].Level, got[1].Level, tc.level)
			}
			for _, l := range got {
				if l.Fields["task"] != "tidy" || l.Fields["run_id"] == nil || l.Fields["run_id"] != got[0].Fields["run_id"] {
					t.Errorf("fields: %v", l.Fields)
				}
			}
		})
	}
}
