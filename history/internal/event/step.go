package event

import (
	"math"
	"time"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

const (
	StepRunning = "RUNNING"
	StepPassed  = "PASSED"
	StepFailed  = "FAILED"
)

type stepKey struct{ Run, Milestone, Step string }

type step struct {
	Status     string
	StartedAt  time.Time
	DurationMS int32
	Error      string
	FirstPos   int64
}

func stepOf(run string, e *v1.Event) (stepKey, bool) {
	switch k := e.GetKind().(type) {
	case *v1.Event_StepStart:
		return stepKey{run, k.StepStart.GetMilestone(), k.StepStart.GetStep()}, true
	case *v1.Event_StepPass:
		return stepKey{run, k.StepPass.GetMilestone(), k.StepPass.GetStep()}, true
	case *v1.Event_StepFail:
		return stepKey{run, k.StepFail.GetMilestone(), k.StepFail.GetStep()}, true
	}
	return stepKey{}, false
}

// apply дополняет шаг событием. s == nil значит, что о шаге слышим впервые.
// Начало может прийти после конца или не прийти вовсе, если тест шлёт события
// сам, без SDK.
func apply(s *step, e *v1.Event, pos int64) *step {
	at := e.GetTime().AsTime()
	first := s == nil
	if first {
		s = &step{Status: StepRunning, StartedAt: at, FirstPos: pos}
	}
	finish := func(status string, durationMS int32, failure string) {
		s.Status, s.Error = status, failure
		switch {
		case durationMS > 0 && first:
			s.StartedAt = at.Add(-time.Duration(durationMS) * time.Millisecond)
			s.DurationMS = durationMS
		case durationMS > 0:
			s.DurationMS = durationMS
		default:
			s.DurationMS = milliseconds(at.Sub(s.StartedAt))
		}
	}
	switch k := e.GetKind().(type) {
	case *v1.Event_StepStart:
		if s.Status == StepRunning {
			s.StartedAt = at
		}
	case *v1.Event_StepPass:
		finish(StepPassed, k.StepPass.GetDurationMs(), "")
	case *v1.Event_StepFail:
		finish(StepFailed, k.StepFail.GetDurationMs(), k.StepFail.GetError())
	}
	return s
}

func milliseconds(d time.Duration) int32 {
	return int32(min(max(d.Milliseconds(), 0), math.MaxInt32))
}
