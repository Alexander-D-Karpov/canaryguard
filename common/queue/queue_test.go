package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.akarpov.ru/canaryguard/common/errs"
)

func open(t *testing.T, dir string, opts Options) *Queue {
	t.Helper()
	q, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		select {
		case <-q.closing: // тест закрыл сам
		default:
			_ = q.Close()
		}
	})
	return q
}

func push(t *testing.T, q *Queue, records ...string) {
	t.Helper()
	for _, r := range records {
		if err := q.Push([]byte(r)); err != nil {
			t.Fatal(err)
		}
	}
}

func next(t *testing.T, q *Queue, limit int, want ...string) Batch {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, err := q.Next(ctx, limit, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range b.Records {
		got = append(got, string(r))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	return b
}

func ack(t *testing.T, q *Queue, b Batch) {
	t.Helper()
	if err := q.Ack(b); err != nil {
		t.Fatal(err)
	}
}

func TestOrderAndAck(t *testing.T) {
	q := open(t, t.TempDir(), Options{})
	push(t, q, "a", "b", "c")
	ack(t, q, next(t, q, 2, "a", "b"))
	if q.Len() != 1 {
		t.Fatalf("Len = %d, want 1", q.Len())
	}
	next(t, q, 10, "c")
}

func TestUnackedComesBackAfterRestart(t *testing.T) {
	dir := t.TempDir()
	q := open(t, dir, Options{})
	push(t, q, "a", "b", "c")
	ack(t, q, next(t, q, 1, "a"))
	next(t, q, 1, "b")
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	next(t, open(t, dir, Options{}), 10, "b", "c")
}

func TestRetryReturnsToFirstUnacked(t *testing.T) {
	q := open(t, t.TempDir(), Options{})
	push(t, q, "a", "b")
	next(t, q, 10, "a", "b")
	q.Retry()
	next(t, q, 10, "a", "b")
}

func TestTornTailIsCutAtEveryByte(t *testing.T) {
	src := t.TempDir()
	q := open(t, src, Options{})
	push(t, q, "first", "second")
	name := filepath.Base(q.path(0))
	whole, err := os.ReadFile(filepath.Join(src, name))
	if err != nil {
		t.Fatal(err)
	}
	firstEnd := headerSize + recordHeader + len("first")
	for cut := firstEnd; cut < len(whole); cut++ {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), whole[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		q := open(t, dir, Options{})
		push(t, q, "third")
		next(t, q, 10, "first", "third")
	}
}

func TestSegmentsAreRemovedAfterAck(t *testing.T) {
	dir := t.TempDir()
	q := open(t, dir, Options{Segment: 32})
	for i := range 10 {
		push(t, q, fmt.Sprintf("record-%02d", i))
	}
	before, _ := listSegments(dir)
	b, err := q.Next(t.Context(), 100, 1<<20)
	if err != nil || len(b.Records) != 10 {
		t.Fatalf("%d records, %v", len(b.Records), err)
	}
	ack(t, q, b)
	after, _ := listSegments(dir)
	if len(before) < 5 || len(after) != 1 {
		t.Fatalf("segments before %d, after %d", len(before), len(after))
	}
	push(t, q, "again")
	next(t, q, 10, "again")
}

func TestFullQueueRejectsAndRecovers(t *testing.T) {
	q := open(t, t.TempDir(), Options{Limit: 64, Segment: 16})
	record := bytes.Repeat([]byte("x"), 20)
	push(t, q, string(record), string(record))
	err := q.Push(record)
	if !errors.Is(err, ErrFull) || !errors.Is(err, errs.Exhausted) {
		t.Fatalf("err = %v, want ErrFull", err)
	}
	b, err := q.Next(t.Context(), 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ack(t, q, b)
	if err := q.Push(record); err != nil {
		t.Fatalf("after ack: %v", err)
	}
}

// Весь объём может лежать в одном сегменте. Подтверждённый, он не должен
// занимать место вечно.
func TestFullSingleSegmentRecovers(t *testing.T) {
	dir := t.TempDir()
	q := open(t, dir, Options{Limit: 64, Segment: 64})
	record := string(bytes.Repeat([]byte("x"), 20))
	push(t, q, record, record)
	if err := q.Push([]byte(record)); !errors.Is(err, ErrFull) {
		t.Fatalf("err = %v, want ErrFull", err)
	}
	ack(t, q, next(t, q, 10, record, record))
	push(t, q, "again")
	next(t, q, 10, "again")
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	next(t, open(t, dir, Options{}), 10, "again")
}

func TestNextIsLimitedByBytes(t *testing.T) {
	q := open(t, t.TempDir(), Options{})
	push(t, q, "12345", "67890", "abcde")
	for _, want := range [][]string{{"12345", "67890"}, {"abcde"}} {
		b, err := q.Next(t.Context(), 10, 6)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%s", b.Records) != fmt.Sprint(want) {
			t.Fatalf("got %s, want %s", b.Records, want)
		}
	}
	// Запись больше предела всё равно должна пройти, иначе очередь встанет.
	push(t, q, "a very long record")
	b, err := q.Next(t.Context(), 10, 1)
	if err != nil || len(b.Records) != 1 {
		t.Fatalf("%d records, %v", len(b.Records), err)
	}
}

func TestEmptyRecordIsRejected(t *testing.T) {
	q := open(t, t.TempDir(), Options{})
	if err := q.Push(nil); !errors.Is(err, errs.Invalid) {
		t.Fatalf("err = %v, want invalid", err)
	}
}

// После сбоя питания файл может оказаться длиннее записанного, с нулями в
// хвосте. Порча посередине на сбой не похожа, её надо показать.
func TestDamage(t *testing.T) {
	for name, tc := range map[string]struct {
		segment int64
		spoil   func(t *testing.T, dir string, firsts []uint64)
		want    []string // nil значит, что Open обязан вернуть ErrDamaged
	}{
		"zeros in the tail": {
			segment: 1 << 20,
			spoil: func(t *testing.T, dir string, firsts []uint64) {
				appendTo(t, segmentPath(dir, firsts[0]), make([]byte, 4096))
			},
			want: []string{"one", "two", "three"},
		},
		"flipped byte in the last record": {
			segment: 1 << 20,
			spoil: func(t *testing.T, dir string, firsts []uint64) {
				flip(t, segmentPath(dir, firsts[0]), -1)
			},
			want: []string{"one", "two"},
		},
		"flipped byte in the middle": {
			segment: 1 << 20,
			spoil: func(t *testing.T, dir string, firsts []uint64) {
				flip(t, segmentPath(dir, firsts[0]), headerSize)
			},
		},
		"torn segment that is not the last": {
			segment: 1,
			spoil: func(t *testing.T, dir string, firsts []uint64) {
				if err := os.Truncate(segmentPath(dir, firsts[1]), 5); err != nil {
					t.Fatal(err)
				}
			},
		},
		"ack is past the end": {
			segment: 1 << 20,
			spoil: func(t *testing.T, dir string, _ []uint64) {
				if err := writeAck(dir, 99); err != nil {
					t.Fatal(err)
				}
			},
		},
		"person removed a segment": {
			segment: 1,
			spoil: func(t *testing.T, dir string, firsts []uint64) {
				if err := os.Remove(segmentPath(dir, firsts[1])); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"one", "three"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			q := open(t, dir, Options{Segment: tc.segment})
			push(t, q, "one", "two", "three")
			if err := q.Close(); err != nil {
				t.Fatal(err)
			}
			firsts, err := listSegments(dir)
			if err != nil {
				t.Fatal(err)
			}
			tc.spoil(t, dir, firsts)
			if tc.want == nil {
				if _, err := Open(dir, Options{}); !errors.Is(err, ErrDamaged) {
					t.Fatalf("err = %v, want ErrDamaged", err)
				}
				return
			}
			q = open(t, dir, Options{})
			next(t, q, 10, tc.want...)
			push(t, q, "after")
			next(t, q, 10, "after")
		})
	}
}

func segmentPath(dir string, first uint64) string { return (&Queue{dir: dir}).path(first) }

func appendTo(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
}

// Одновременные записи делят один fsync, поэтому восемь писателей не в восемь
// раз медленнее одного.
func TestConcurrentPushesShareChunks(t *testing.T) {
	dir := t.TempDir()
	q := open(t, dir, Options{})
	const writers, each = 32, 20
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				if err := q.Push([]byte("event")); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	info, err := os.Stat(q.path(0))
	if err != nil {
		t.Fatal(err)
	}
	const records = writers * each
	chunks := (info.Size() - records*(recordHeader+5)) / headerSize
	if q.Len() != records || chunks > records/2 {
		t.Fatalf("%d records in %d chunks", q.Len(), chunks)
	}
}

func TestPushAfterClose(t *testing.T) {
	q, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	if err := q.Push([]byte("x")); !errors.Is(err, errs.Unavailable) {
		t.Fatalf("err = %v, want unavailable", err)
	}
}

func flip(t *testing.T, path string, at int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if at < 0 {
		at += len(raw)
	}
	raw[at] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNextWaitsForPushAndCancel(t *testing.T) {
	q := open(t, t.TempDir(), Options{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = q.Push([]byte("late"))
	}()
	ack(t, q, next(t, q, 1, "late"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.Next(ctx, 1, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
}

func TestConcurrentPushLosesNothing(t *testing.T) {
	q := open(t, t.TempDir(), Options{Segment: 1 << 10})
	const writers, each = 8, 50
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if err := q.Push(fmt.Appendf(nil, "%d/%d", w, i)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	seen := map[string]bool{}
	for len(seen) < writers*each {
		b, err := q.Next(t.Context(), 7, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range b.Records {
			if seen[string(r)] {
				t.Fatalf("%s came twice", r)
			}
			seen[string(r)] = true
		}
		ack(t, q, b)
	}
	wg.Wait()
}

func BenchmarkPush100Events(b *testing.B) {
	q, err := Open(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer q.Close()
	record := bytes.Repeat([]byte("e"), 15<<10) // примерно 100 событий
	for b.Loop() {
		if err := q.Push(record); err != nil {
			b.Fatal(err)
		}
		batch, err := q.Next(b.Context(), 1, 1<<20)
		if err != nil {
			b.Fatal(err)
		}
		if err := q.Ack(batch); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPushFrom200Clients(b *testing.B) {
	q, err := Open(b.TempDir(), Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer q.Close()
	record := bytes.Repeat([]byte("e"), 1<<10)
	b.SetParallelism(200)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := q.Push(record); err != nil {
				b.Error(err)
			}
		}
	})
}
