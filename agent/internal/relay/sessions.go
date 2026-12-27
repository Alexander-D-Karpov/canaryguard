// Package relay принимает телеметрию по локальному токену, не раскрывая тесту токен платформы.
package relay

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"

	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
)

// Sessions связывает токен контейнера с активным запуском.
type Sessions struct {
	mu      sync.Mutex
	byToken map[string]*Session
	byRun   map[string]*Session
}

func NewSessions() *Sessions {
	return &Sessions{byToken: map[string]*Session{}, byRun: map[string]*Session{}}
}

type Session struct {
	RunID string
	Token string

	platformToken string
	owner         *Sessions

	mu      sync.Mutex
	last    time.Time
	failure string
}

// Open начинает принимать события запуска. platformToken уходит только на
// платформу. В конце зовите Close.
func (s *Sessions) Open(runID, platformToken string) *Session {
	x := &Session{RunID: runID, Token: auth.KeyPrefix + rand.Text(), platformToken: platformToken, owner: s, last: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byToken[x.Token], s.byRun[runID] = x, x
	return x
}

func (x *Session) Close() {
	x.owner.mu.Lock()
	defer x.owner.mu.Unlock()
	delete(x.owner.byToken, x.Token)
	delete(x.owner.byRun, x.RunID)
}

func (s *Sessions) VerifyKey(_ context.Context, token string) (auth.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.byToken[token]
	if !ok {
		return auth.Principal{}, fmt.Errorf("token does not belong to a running test: %w", errs.Unauthenticated)
	}
	return auth.ForRun(x.RunID, "local", ""), nil
}

func (s *Sessions) from(ctx context.Context) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.byRun[auth.From(ctx).RunID]; ok {
		return x, nil
	}
	return nil, fmt.Errorf("run is over: %w", errs.Unauthenticated)
}

func (x *Session) Touch() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.last = time.Now()
}

func (x *Session) LastActivity() time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.last
}

// Failure возвращает первую ошибку шага для уведомления.
func (x *Session) Failure() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.failure
}

func (x *Session) failed(step, reason string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.failure != "" {
		return
	}
	x.failure = step
	if reason != "" {
		x.failure += ": " + reason
	}
}
