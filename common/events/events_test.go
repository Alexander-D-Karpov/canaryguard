package events

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

func pass(name string) *v1.Event {
	return &v1.Event{Kind: &v1.Event_StepPass{StepPass: &v1.StepPass{Step: name}}}
}

func logLine(text string) *v1.Event {
	return &v1.Event{Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: text}}}
}

func TestBadEventsDoNotSpoilTheRest(t *testing.T) {
	long := strings.Repeat("я", maxName+1)
	good, bad := Normalize([]*v1.Event{
		pass("Log in"),
		{},
		{Kind: &v1.Event_Heartbeat{Heartbeat: &v1.Heartbeat{}}},
		pass(" "),
		pass(long),
		pass(long[:2*maxName]),
		{Kind: &v1.Event_FileAttached{FileAttached: &v1.FileAttached{}}},
		{Kind: &v1.Event_StepFail{StepFail: &v1.StepFail{Step: "x", DurationMs: -1}}},
		logLine(""),
		{Id: strings.Repeat("i", maxID+1), Kind: &v1.Event_Heartbeat{Heartbeat: &v1.Heartbeat{}}},
	}, time.Now())
	if len(good) != 4 {
		t.Errorf("%d good events, want 4", len(good))
	}
	var indexes []int32
	for _, r := range bad {
		indexes = append(indexes, r.GetIndex())
		if r.GetReason() == "" {
			t.Errorf("event %d has no reason", r.GetIndex())
		}
	}
	if want := []int32{1, 3, 4, 6, 7, 9}; !equal(indexes, want) {
		t.Errorf("rejected %v, want %v", indexes, want)
	}
}

func equal(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFillsIDAndTime(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ sent, want time.Duration }{
		"recent": {-time.Hour, -time.Hour}, "a bit ahead": {time.Minute, time.Minute},
		"far ahead": {time.Hour, 0}, "too old": {-49 * time.Hour, 0},
	} {
		e := pass("x")
		e.Id, e.Time = "mine", timestamppb.New(now.Add(tc.sent))
		Normalize([]*v1.Event{e}, now)
		if got := e.GetTime().AsTime().Sub(now); got != tc.want || e.GetId() != "mine" {
			t.Errorf("%s: time %v, id %q", name, got, e.GetId())
		}
	}
	a, b := pass("x"), pass("x")
	Normalize([]*v1.Event{a, b}, now)
	if a.GetId() == "" || a.GetId() == b.GetId() || !a.GetTime().AsTime().Equal(now) {
		t.Errorf("%v and %v", a, b)
	}
}

func TestLongTextIsCutBetweenCharacters(t *testing.T) {
	// Граница 16 КБ приходится на середину двухбайтной буквы.
	e := logLine("a" + strings.Repeat("я", maxText) + "\x00")
	Normalize([]*v1.Event{e}, time.Now())
	text := e.GetLogChunk().GetText()
	if !utf8.ValidString(text) || !strings.HasSuffix(text, "я"+cutMark) || len(text) > maxText+len(cutMark) {
		t.Fatalf("%d bytes, ends with %q", len(text), text[len(text)-20:])
	}
}
