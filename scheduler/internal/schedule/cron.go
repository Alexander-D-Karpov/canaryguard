package schedule

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // в образе без системной базы часовых поясов

	"github.com/robfig/cron/v3"

	"go.akarpov.ru/canaryguard/common/errs"
)

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

type Timing struct {
	Cron     string
	Timezone string

	next func(time.Time) time.Time
}

// ParseTiming разбирает cron и пояс. Пустой пояс это UTC.
func ParseTiming(expr, timezone string) (Timing, error) {
	expr, timezone = strings.Join(strings.Fields(expr), " "), strings.TrimSpace(timezone)
	if timezone == "" {
		timezone = "UTC"
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || timezone == "Local" {
		return Timing{}, fmt.Errorf("time zone %q is not known, use a name like Europe/Moscow: %w", timezone, errs.Invalid)
	}
	// Пояс задаётся отдельным полем, а не префиксом TZ=, который понимает cron.
	if strings.Contains(expr, "=") {
		return Timing{}, fmt.Errorf("cron %q must have five fields: %w", expr, errs.Invalid)
	}
	s, err := parser.Parse(expr)
	if err != nil {
		return Timing{}, fmt.Errorf("cron %q is not valid, %v: %w", expr, err, errs.Invalid)
	}
	t := Timing{expr, timezone, func(after time.Time) time.Time { return s.Next(after.In(loc)) }}
	if t.next(time.Now()).IsZero() {
		return Timing{}, fmt.Errorf("cron %q never fires: %w", expr, errs.Invalid)
	}
	return t, nil
}

func (t Timing) Next(after time.Time) time.Time { return t.next(after) }

func (t Timing) Upcoming(after time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	for range n {
		if after = t.next(after); after.IsZero() {
			break
		}
		out = append(out, after)
	}
	return out
}

// lastDue возвращает последний наступивший срок, начиная с due. После простоя
// сроков накопилось много, но запустить надо один, самый свежий.
func (t Timing) lastDue(due, now time.Time) time.Time {
	// Перебирать минуты за месяцы простоя незачем: если срок был в последние
	// двое суток, остальные не важны.
	if recent := now.Add(-48 * time.Hour); due.Before(recent) {
		if next := t.next(recent); !next.IsZero() && !next.After(now) {
			due = next
		}
	}
	for {
		next := t.next(due)
		if next.IsZero() || next.After(now) {
			return due
		}
		due = next
	}
}
