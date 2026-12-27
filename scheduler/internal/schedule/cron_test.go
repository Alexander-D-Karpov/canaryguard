package schedule

import (
	"errors"
	"testing"
	"time"

	"go.akarpov.ru/canaryguard/common/errs"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestNextAcrossTimeZones(t *testing.T) {
	for name, tc := range map[string]struct{ cron, zone, after, want string }{
		"every five minutes": {"*/5 * * * *", "", "2026-12-27T15:42:10Z", "2026-12-27T15:45:00Z"},
		"moscow morning":     {"0 9 * * *", "Europe/Moscow", "2026-12-27T00:00:00Z", "2026-12-27T06:00:00Z"},
		// 29 марта 2026 в Берлине часа с 02:00 до 03:00 нет.
		"spring forward": {"30 2 * * *", "Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z"},
		// 25 октября 2026 час с 02:00 до 03:00 идёт дважды, запуск один.
		"fall back":       {"30 2 * * *", "Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T00:30:00Z"},
		"fall back again": {"30 2 * * *", "Europe/Berlin", "2026-10-25T01:45:00Z", "2026-10-26T01:30:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			timing, err := ParseTiming(tc.cron, tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			if got := timing.Next(at(t, tc.after)); !got.Equal(at(t, tc.want)) {
				t.Fatalf("got %v, want %v", got.UTC(), tc.want)
			}
		})
	}
}

func TestLastDue(t *testing.T) {
	for name, tc := range map[string]struct{ cron, due, now, want string }{
		"on time":          {"* * * * *", "2026-12-27T15:00:00Z", "2026-12-27T15:00:00Z", "2026-12-27T15:00:00Z"},
		"an hour down":     {"* * * * *", "2026-12-27T15:00:00Z", "2026-12-27T16:00:30Z", "2026-12-27T16:00:00Z"},
		"a year down":      {"* * * * *", "2025-12-27T15:00:00Z", "2026-12-27T16:00:30Z", "2026-12-27T16:00:00Z"},
		"rare and old":     {"0 0 1 * *", "2026-10-01T00:00:00Z", "2026-12-27T16:00:00Z", "2026-12-01T00:00:00Z"},
		"rare, single due": {"0 0 1 1 *", "2026-01-01T00:00:00Z", "2026-12-27T16:00:00Z", "2026-01-01T00:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			timing, err := ParseTiming(tc.cron, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := timing.lastDue(at(t, tc.due), at(t, tc.now)); !got.Equal(at(t, tc.want)) {
				t.Fatalf("got %v, want %v", got.UTC(), tc.want)
			}
		})
	}
}

func TestBadTiming(t *testing.T) {
	for name, tc := range map[string]struct{ cron, zone string }{
		"empty": {"", ""}, "six fields": {"* * * * * *", ""}, "word": {"@daily", ""}, "range": {"61 * * * *", ""},
		"zone inside": {"TZ=UTC * * * *", ""}, "never": {"0 0 30 2 *", ""}, "bad zone": {"* * * * *", "Mars/Base"}, "local": {"* * * * *", "Local"},
	} {
		if _, err := ParseTiming(tc.cron, tc.zone); !errors.Is(err, errs.Invalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
}
