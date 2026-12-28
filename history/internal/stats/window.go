package stats

import (
	"fmt"
	"time"

	"go.akarpov.ru/canaryguard/common/errs"
)

const Buckets = 48

// Window это отрезок времени от Start до End, не включая End.
type Window struct{ Start, End time.Time }

// NewWindow принимает только час, сутки, 7 и 30 дней: так отрезки всегда ровные, а
// запрос к базе не может оказаться сколь угодно большим.
func NewWindow(length time.Duration, now time.Time) (Window, error) {
	switch length {
	case time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour:
	default:
		return Window{}, fmt.Errorf("window is %v, want 1h, 24h, 168h or 720h: %w", length, errs.Invalid)
	}
	// Конец чуть в будущем, чтобы вошёл и запуск, который закончился сейчас.
	end := now.Truncate(time.Minute).Add(time.Minute)
	return Window{end.Add(-length), end}, nil
}

func (w Window) Bucket() time.Duration { return w.End.Sub(w.Start) / Buckets }

func (w Window) At(i int) time.Time { return w.Start.Add(time.Duration(i) * w.Bucket()) }
