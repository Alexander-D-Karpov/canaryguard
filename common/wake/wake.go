// Package wake будит всех, кто ждёт изменений внутри одного процесса.
package wake

import (
	"context"
	"sync"
	"time"
)

// Signal не хранит данных, только сообщает, что пора проверить их заново.
// Нулевое значение готово к работе.
type Signal struct {
	mu sync.Mutex
	ch chan struct{}
}

// Changed возвращает канал, который закроется при следующем Notify.
// Берите его до проверки данных, иначе можно проспать изменение.
func (s *Signal) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *Signal) Notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}

// Wait ждёт changed, но не дольше limit. Предел страхует от изменений, которые
// сделал другой процесс. Ошибку возвращает, только если отменили ctx.
func Wait(ctx context.Context, changed <-chan struct{}, limit time.Duration) error {
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}
