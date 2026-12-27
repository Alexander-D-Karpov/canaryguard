package run

import (
	"testing"
	"time"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

func TestTransitions(t *testing.T) {
	all := []Status{Queued, Running, Passed, Failed, TimedOut, Error, Lost, Skipped}
	allowed := map[[2]Status]bool{
		{Queued, Running}: true, {Queued, Skipped}: true, {Queued, Error}: true,
		{Running, Passed}: true, {Running, Failed}: true, {Running, TimedOut}: true, {Running, Error}: true, {Running, Lost}: true,
		{Lost, Passed}: true, {Lost, Failed}: true, {Lost, TimedOut}: true, {Lost, Error}: true,
	}
	for _, from := range all {
		for _, to := range all {
			if got := from.CanBecome(to); got != allowed[[2]Status{from, to}] {
				t.Errorf("%s to %s: %v", from, to, got)
			}
		}
	}
}

func TestConclude(t *testing.T) {
	for _, tc := range []struct {
		outcome v1.Outcome
		code    int32
		message string
		status  Status
		reason  string
	}{
		{v1.Outcome_OUTCOME_EXITED, 0, "ignored", Passed, ""},
		{v1.Outcome_OUTCOME_EXITED, 3, "", Failed, "test exited with code 3"},
		{v1.Outcome_OUTCOME_TIMEOUT, 137, "ran longer than 2 min", TimedOut, "ran longer than 2 min"},
		{v1.Outcome_OUTCOME_SILENCE, 137, "no activity for 60 s", TimedOut, "no activity for 60 s"},
		{v1.Outcome_OUTCOME_OOM_KILLED, 137, "", Error, "out of memory"},
		{v1.Outcome_OUTCOME_IMAGE_PULL_FAILED, 0, "image not found: x", Error, "image not found: x"},
		{v1.Outcome_OUTCOME_START_FAILED, 0, "", Error, "container did not start"},
		{v1.Outcome_OUTCOME_AGENT_STOPPED, 0, "", Error, "agent was stopped"},
		{v1.Outcome_OUTCOME_KILLED, 137, "", Error, "test was killed by something outside the platform"},
	} {
		status, reason, err := Conclude(tc.outcome, tc.code, tc.message)
		if err != nil || status != tc.status || reason != tc.reason {
			t.Errorf("%v: %s %q %v", tc.outcome, status, reason, err)
		}
	}
	if _, _, err := Conclude(v1.Outcome_OUTCOME_UNSPECIFIED, 0, ""); err == nil {
		t.Error("unspecified outcome is accepted")
	}
}

func TestPlausibleTime(t *testing.T) {
	taken := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	now := taken.Add(time.Minute)
	for name, tc := range map[string]struct{ started, finished, wantStart, wantFinish time.Duration }{
		"good clock":        {2 * time.Second, 12 * time.Second, 2 * time.Second, 12 * time.Second},
		"clock is behind":   {-time.Hour, -time.Hour + 10*time.Second, 0, 10 * time.Second},
		"clock is ahead":    {time.Hour, time.Hour + 10*time.Second, 0, 10 * time.Second},
		"finish before":     {10 * time.Second, 5 * time.Second, 0, 0},
		"longer than lived": {-time.Hour, time.Hour, 0, time.Minute},
	} {
		s, f := plausible(taken, now, taken.Add(tc.started), taken.Add(tc.finished))
		if s.Sub(taken) != tc.wantStart || f.Sub(taken) != tc.wantFinish {
			t.Errorf("%s: %v to %v", name, s.Sub(taken), f.Sub(taken))
		}
	}
}
