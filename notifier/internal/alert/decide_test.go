package alert

import "testing"

func TestDecide(t *testing.T) {
	// История новыми первыми: F неудача, . успех.
	for _, tc := range []struct {
		history   string
		threshold int
		open      bool
		want      Action
		streak    int
	}{
		{"", 1, false, Nothing, 0},
		{".", 1, false, Nothing, 0},
		{"F", 1, false, Failure, 1},
		{"F.", 1, false, Failure, 1},
		{"FF", 1, true, Nothing, 2},    // уже сообщили
		{"F", 3, false, Nothing, 1},    // ещё мало
		{"FF.F", 3, false, Nothing, 2}, // не подряд
		{"FFF.", 3, false, Failure, 3},
		{"FFFFF", 3, false, Failure, 5}, // порог уменьшили посреди поломки
		{".FFF", 3, true, Recovery, 0},
		{".F", 3, false, Nothing, 0}, // до порога не дошло, сообщать не о чем
		{"F.FF", 3, true, Nothing, 1},
		{"..", 1, true, Recovery, 0},
	} {
		var h []Result
		for _, c := range tc.history {
			h = append(h, Result{Failed: c == 'F'})
		}
		if got, streak := Decide(h, tc.threshold, tc.open); got != tc.want || streak != tc.streak {
			t.Errorf("%q, threshold %d, open %v: %q after %d, want %q after %d", tc.history, tc.threshold, tc.open, got, streak, tc.want, tc.streak)
		}
	}
}
