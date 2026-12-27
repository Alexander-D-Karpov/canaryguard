// Package account отвечает за вход людей. Пользователь пока один, его логин и
// пароль задаёт установка.
package account

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
)

const (
	maxFailures   = 5
	failureWindow = time.Minute
)

type User struct {
	ID    string
	Login string
}

// Store хранит людей и считает неудачные попытки входа. Счётчик живёт в памяти:
// экземпляр control один, а перезапустить его снаружи нельзя.
type Store struct {
	db    *pgxpool.Pool
	decoy string // хеш, с которым сверяем пароль несуществующего логина

	mu       sync.Mutex
	failures map[string][]time.Time
}

func NewStore(db *pgxpool.Pool) *Store {
	return &Store{db: db, decoy: hashPassword("decoy"), failures: make(map[string][]time.Time)}
}

// Ensure создаёт пользователя из конфига или меняет ему пароль, если в конфиге
// он теперь другой.
func (s *Store) Ensure(ctx context.Context, login, password string) error {
	login = normalize(login)
	var hash string
	err := s.db.QueryRow(ctx, "SELECT password_hash FROM users WHERE login = $1", login).Scan(&hash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read user: %w", err)
	case checkPassword(hash, password):
		return nil
	}
	_, err = s.db.Exec(ctx, `
		INSERT INTO users (id, login, password_hash) VALUES ($1, $2, $3)
		ON CONFLICT (login) DO UPDATE SET password_hash = excluded.password_hash`,
		id.New(), login, hashPassword(password))
	if err != nil {
		return fmt.Errorf("save user: %w", err)
	}
	return nil
}

// Login проверяет пароль. Неизвестный логин и неверный пароль отвечают
// одинаково и за одинаковое время.
func (s *Store) Login(ctx context.Context, login, password string) (User, error) {
	login = normalize(login)
	if !s.allowed(login) {
		return User{}, fmt.Errorf("too many attempts, try again in a minute: %w", errs.Exhausted)
	}
	u := User{Login: login}
	hash := s.decoy
	err := s.db.QueryRow(ctx, "SELECT id, password_hash FROM users WHERE login = $1", login).Scan(&u.ID, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return User{}, fmt.Errorf("read user: %w", err)
	}
	if match := checkPassword(hash, password); !match || u.ID == "" {
		s.failed(login)
		return User{}, fmt.Errorf("wrong login or password: %w", errs.Unauthenticated)
	}
	s.mu.Lock()
	delete(s.failures, login)
	s.mu.Unlock()
	return u, nil
}

func (s *Store) allowed(login string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(recent(s.failures[login])) < maxFailures
}

func (s *Store) failed(login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Заодно забываем старое, иначе перебор логинов съел бы память.
	for other, at := range s.failures {
		if len(recent(at)) == 0 {
			delete(s.failures, other)
		}
	}
	s.failures[login] = append(recent(s.failures[login]), time.Now())
}

func recent(at []time.Time) []time.Time {
	for len(at) > 0 && time.Since(at[0]) > failureWindow {
		at = at[1:]
	}
	return at
}

func normalize(login string) string { return strings.ToLower(strings.TrimSpace(login)) }
