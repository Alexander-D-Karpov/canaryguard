package run

import (
	"fmt"
	"slices"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/errs"
)

type Status string

// LOST может смениться фактическим результатом, когда агент восстановит связь.
const (
	Queued   Status = "QUEUED"
	Running  Status = "RUNNING"
	Passed   Status = "PASSED"
	Failed   Status = "FAILED"
	TimedOut Status = "TIMED_OUT"
	Error    Status = "ERROR"
	Lost     Status = "LOST"
	Skipped  Status = "SKIPPED"
)

var transitions = map[Status][]Status{
	Queued:  {Running, Skipped, Error},
	Running: {Passed, Failed, TimedOut, Error, Lost},
	Lost:    {Passed, Failed, TimedOut, Error},
}

func (s Status) CanBecome(next Status) bool { return slices.Contains(transitions[s], next) }

func (s Status) Active() bool { return s == Queued || s == Running }

var protoStatus = map[Status]v1.RunStatus{
	Queued:   v1.RunStatus_RUN_STATUS_QUEUED,
	Running:  v1.RunStatus_RUN_STATUS_RUNNING,
	Passed:   v1.RunStatus_RUN_STATUS_PASSED,
	Failed:   v1.RunStatus_RUN_STATUS_FAILED,
	TimedOut: v1.RunStatus_RUN_STATUS_TIMED_OUT,
	Error:    v1.RunStatus_RUN_STATUS_ERROR,
	Lost:     v1.RunStatus_RUN_STATUS_LOST,
	Skipped:  v1.RunStatus_RUN_STATUS_SKIPPED,
}

func StatusFromProto(s v1.RunStatus) (Status, error) {
	for status, p := range protoStatus {
		if p == s {
			return status, nil
		}
	}
	return "", fmt.Errorf("unknown status %v: %w", s, errs.Invalid)
}

// Conclude переводит то, что случилось с контейнером, в итог запуска. message
// это подробность от агента, без неё причину называем сами.
func Conclude(outcome v1.Outcome, exitCode int32, message string) (Status, string, error) {
	status, reason := Error, ""
	switch outcome {
	case v1.Outcome_OUTCOME_EXITED:
		if exitCode == 0 {
			return Passed, "", nil
		}
		status, reason = Failed, fmt.Sprintf("test exited with code %d", exitCode)
	case v1.Outcome_OUTCOME_TIMEOUT:
		status, reason = TimedOut, "ran longer than allowed"
	case v1.Outcome_OUTCOME_SILENCE:
		status, reason = TimedOut, "no activity for too long"
	case v1.Outcome_OUTCOME_OOM_KILLED:
		reason = "out of memory"
	case v1.Outcome_OUTCOME_IMAGE_PULL_FAILED:
		reason = "image not found"
	case v1.Outcome_OUTCOME_START_FAILED:
		reason = "container did not start"
	case v1.Outcome_OUTCOME_AGENT_STOPPED:
		reason = "agent was stopped"
	case v1.Outcome_OUTCOME_KILLED:
		reason = "test was killed by something outside the platform"
	default:
		return "", "", fmt.Errorf("unknown outcome %v: %w", outcome, errs.Invalid)
	}
	if message != "" {
		reason = message
	}
	return status, reason, nil
}
