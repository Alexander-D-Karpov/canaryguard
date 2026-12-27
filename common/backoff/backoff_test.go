package backoff

import (
	"testing"
	"time"
)

func TestGrowsToMaxAndResets(t *testing.T) {
	b := Backoff{Min: time.Second, Max: 30 * time.Second}
	for _, full := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		full *= time.Second
		if d := b.Next(); d < full/2 || d > full {
			t.Fatalf("pause %v, want %v to %v", d, full/2, full)
		}
	}
	b.Reset()
	if d := b.Next(); d > time.Second {
		t.Fatalf("after reset %v, want at most 1s", d)
	}
}
