// Package events проверяет события от теста одинаково на платформе и у агента:
// тест получает один и тот же ответ, есть у агента связь или нет.
package events

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/id"
)

const Max = 500

const RetryAfter = "5"

const (
	maxName = 200
	maxID   = 100
	maxText = 16 << 10
	cutMark = "... truncated"

	// Часам теста верим в этих пределах, иначе ставим время приёма. Назад предел
	// большой: узел без связи присылает события позже.
	maxAhead = 5 * time.Minute
	maxAge   = 48 * time.Hour
)

// Normalize заполняет незаданное, обрезает длинное и отсеивает негодное. Одно
// плохое событие не портит остальные.
func Normalize(events []*v1.Event, now time.Time) (good []*v1.Event, bad []*v1.RejectedEvent) {
	for i, e := range events {
		if err := fix(e, now); err != nil {
			bad = append(bad, &v1.RejectedEvent{Index: int32(i), Reason: err.Error()})
			continue
		}
		good = append(good, e)
	}
	return good, bad
}

func fix(e *v1.Event, now time.Time) error {
	if e.GetKind() == nil {
		return errors.New("event has no kind, for example step_pass")
	}
	if len(e.GetId()) > maxID {
		return fmt.Errorf("id is longer than %d bytes", maxID)
	}
	if e.GetId() == "" {
		e.Id = id.New()
	}
	if at := e.GetTime(); at == nil || at.CheckValid() != nil || at.AsTime().After(now.Add(maxAhead)) || at.AsTime().Before(now.Add(-maxAge)) {
		e.Time = timestamppb.New(now)
	}
	switch k := e.GetKind().(type) {
	case *v1.Event_ScenarioStart:
		return optional("scenario", k.ScenarioStart.GetScenario())
	case *v1.Event_ScenarioComplete:
		return optional("scenario", k.ScenarioComplete.GetScenario())
	case *v1.Event_MilestoneStart:
		return required("milestone", k.MilestoneStart.GetMilestone())
	case *v1.Event_MilestoneComplete:
		return required("milestone", k.MilestoneComplete.GetMilestone())
	case *v1.Event_StepStart:
		return step(k.StepStart.GetStep(), k.StepStart.GetMilestone(), 0)
	case *v1.Event_StepPass:
		return step(k.StepPass.GetStep(), k.StepPass.GetMilestone(), k.StepPass.GetDurationMs())
	case *v1.Event_StepFail:
		k.StepFail.Error = cut(k.StepFail.GetError())
		return step(k.StepFail.GetStep(), k.StepFail.GetMilestone(), k.StepFail.GetDurationMs())
	case *v1.Event_LogChunk:
		k.LogChunk.Text = cut(k.LogChunk.GetText())
		return errors.Join(optional("step", k.LogChunk.GetStep()), optional("milestone", k.LogChunk.GetMilestone()))
	case *v1.Event_Heartbeat:
		return nil
	case *v1.Event_FileAttached:
		return errors.New("file_attached is set by the server, upload the file with PUT /files/{name}")
	default:
		return errors.New("event kind is not known to this server")
	}
}

func step(name, milestone string, durationMS int32) error {
	if durationMS < 0 {
		return errors.New("duration_ms is negative")
	}
	if err := required("step", name); err != nil {
		return err
	}
	return optional("milestone", milestone)
}

func required(what, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("%s has no name", what)
	}
	return optional(what, name)
}

func optional(what, name string) error {
	if utf8.RuneCountInString(name) > maxName {
		return fmt.Errorf("%s name is longer than %d characters", what, maxName)
	}
	if strings.ContainsRune(name, 0) {
		return fmt.Errorf("%s name contains a zero byte", what)
	}
	return nil
}

// cut оставляет первые 16 КБ и не разрезает символ посередине. Нулевые байты
// убирает: база не хранит их в тексте.
func cut(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if len(s) <= maxText {
		return s
	}
	end := maxText
	for !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + cutMark
}
