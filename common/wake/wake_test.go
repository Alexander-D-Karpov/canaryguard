package wake

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestNotifyWakesEveryone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Signal
		start := time.Now()
		for range 3 {
			changed := s.Changed()
			go func() {
				if err := Wait(t.Context(), changed, time.Hour); err != nil {
					t.Error(err)
				}
				if waited := time.Since(start); waited != time.Second {
					t.Errorf("waited %v, want 1s", waited)
				}
			}()
		}
		time.Sleep(time.Second)
		s.Notify()
		synctest.Wait()
	})
}

func TestWaitStopsAtLimitAndOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Signal
		if err := Wait(t.Context(), s.Changed(), time.Minute); err != nil {
			t.Fatalf("limit reached: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := Wait(ctx, s.Changed(), time.Minute); err == nil {
			t.Fatal("canceled context must be reported")
		}
	})
}
