package runner

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

const (
	maxLine    = 16 << 10
	flushLines = 200
	flushBytes = 256 << 10
	flushEvery = 300 * time.Millisecond
	// outputLimit: тест, который печатает без остановки, не должен занять всю
	// очередь узла.
	outputLimit = 10 << 20
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

type output struct {
	put   func([]*v1.Event) error
	touch func()

	mu      sync.Mutex
	pending []*v1.Event
	size    int
	number  int
	total   int
	lost    int
}

func (o *output) add(level v1.LogLevel, line []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.total > outputLimit {
		return
	}
	text := ansi.ReplaceAllString(strings.ToValidUTF8(string(line), "?"), "")
	if o.total += len(line) + 1; o.total > outputLimit {
		level, text = v1.LogLevel_LOG_LEVEL_WARN, fmt.Sprintf("output is larger than %d MB, the rest is not kept", outputLimit>>20)
	}
	o.number++
	o.pending = append(o.pending, &v1.Event{
		Id: fmt.Sprint("out-", o.number), Time: timestamppb.Now(),
		Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: text, Level: level}},
	})
	if o.size += len(text); len(o.pending) >= flushLines || o.size >= flushBytes {
		o.flushLocked()
	}
}

func (o *output) flush() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.flushLocked()
}

func (o *output) flushLocked() {
	if len(o.pending) == 0 {
		return
	}
	if err := o.put(o.pending); err != nil {
		if o.lost == 0 {
			slog.Error("output of a test is lost", "err", err)
		}
		o.lost += len(o.pending)
	}
	o.pending, o.size = nil, 0
}

// keepFlushing отправляет накопленное, пока не отменят ctx: одинокая строка не
// должна ждать, пока соберётся пачка.
func (o *output) keepFlushing(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			o.flush()
		case <-ctx.Done():
			return
		}
	}
}

type stream struct {
	out   *output
	level v1.LogLevel
	rest  []byte
}

func (s *stream) Write(p []byte) (int, error) {
	s.out.touch()
	n := len(p)
	for len(p) > 0 {
		line, rest, ended := bytes.Cut(p, []byte("\n"))
		s.rest, p = append(s.rest, line...), rest
		for len(s.rest) > maxLine {
			s.out.add(s.level, s.rest[:maxLine])
			s.rest = append(s.rest[:0], s.rest[maxLine:]...)
		}
		if ended {
			s.end()
		}
	}
	return n, nil
}

func (s *stream) end() {
	s.out.add(s.level, bytes.TrimSuffix(s.rest, []byte("\r")))
	s.rest = s.rest[:0]
}

func (s *stream) close() {
	if len(s.rest) > 0 {
		s.end()
	}
}
