// Package alert решает, когда слать тревогу, а когда сообщать, что всё снова
// работает.
package alert

import "time"

type Result struct {
	RunID       string
	ScheduledAt time.Time
	Failed      bool
}

type Action string

const (
	Nothing  Action = ""
	Failure  Action = "FAILURE"
	Recovery Action = "RECOVERY"
)

// Decide смотрит на последние итоги расписания, новые первыми, и на то, знает ли
// канал о поломке. Решение зависит только от них, поэтому исправленный задним
// числом итог просто меняет историю, и правило применяется заново.
//
// streak это сколько неудач подряд случилось к последнему запуску.
func Decide(history []Result, threshold int, open bool) (action Action, streak int) {
	for streak < len(history) && history[streak].Failed {
		streak++
	}
	switch {
	case len(history) == 0:
		return Nothing, 0
	case !open && streak >= threshold:
		return Failure, streak
	case open && streak == 0:
		return Recovery, 0
	default:
		return Nothing, streak
	}
}
