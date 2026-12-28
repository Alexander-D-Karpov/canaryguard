package event

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

func TestStepFromEvents(t *testing.T) {
	zero := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	start := func(at time.Duration) *v1.Event {
		return &v1.Event{Time: timestamppb.New(zero.Add(at)), Kind: &v1.Event_StepStart{StepStart: &v1.StepStart{Step: "Pay"}}}
	}
	pass := func(at time.Duration, ms int32) *v1.Event {
		return &v1.Event{Time: timestamppb.New(zero.Add(at)), Kind: &v1.Event_StepPass{StepPass: &v1.StepPass{Step: "Pay", DurationMs: ms}}}
	}
	fail := func(at time.Duration, ms int32) *v1.Event {
		return &v1.Event{Time: timestamppb.New(zero.Add(at)), Kind: &v1.Event_StepFail{StepFail: &v1.StepFail{Step: "Pay", DurationMs: ms, Error: "502"}}}
	}
	const s = time.Second
	for name, tc := range map[string]struct {
		events  []*v1.Event
		status  string
		started time.Duration
		ms      int32
		failure string
	}{
		"still running":           {[]*v1.Event{start(s)}, StepRunning, s, 0, ""},
		"start and pass":          {[]*v1.Event{start(s), pass(3*s, 1900)}, StepPassed, s, 1900, ""},
		"duration from start":     {[]*v1.Event{start(s), pass(3*s, 0)}, StepPassed, s, 2000, ""},
		"pass without start":      {[]*v1.Event{pass(3*s, 500)}, StepPassed, 2500 * time.Millisecond, 500, ""},
		"pass and nothing else":   {[]*v1.Event{pass(3*s, 0)}, StepPassed, 3 * s, 0, ""},
		"fail":                    {[]*v1.Event{start(s), fail(2*s, 1000)}, StepFailed, s, 1000, "502"},
		"start came late":         {[]*v1.Event{pass(3*s, 2000), start(s)}, StepPassed, s, 2000, ""},
		"clock went back":         {[]*v1.Event{start(3 * s), pass(s, 0)}, StepPassed, 3 * s, 0, ""},
		"passed after a failure":  {[]*v1.Event{fail(s, 10), pass(3*s, 20)}, StepPassed, 990 * time.Millisecond, 20, ""},
		"repeated start restarts": {[]*v1.Event{start(s), start(2 * s)}, StepRunning, 2 * s, 0, ""},
	} {
		var got *step
		for i, e := range tc.events {
			got = apply(got, e, int64(i+1))
		}
		if got.Status != tc.status || got.StartedAt.Sub(zero) != tc.started || got.DurationMS != tc.ms || got.Error != tc.failure || got.FirstPos != 1 {
			t.Errorf("%s: %+v", name, *got)
		}
	}
}
