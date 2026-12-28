package run

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
)

// Claim бронирует самый старый запуск из пула среди доступных ключу проектов.
// Чужой проект отсекается здесь, до похода за секретами. Пустой projects значит
// «любой». Заданий нет: ok == false.
//
// Бронь вместо открытой транзакции: пока отвечает control, база не ждёт. Если
// ответа нет, бронь истечёт, и запуск возьмёт кто-то другой.
func (s *Store) Claim(ctx context.Context, pool string, projects []string) (r Run, ok bool, err error) {
	if projects == nil {
		projects = []string{}
	}
	r, err = one(ctx, s.db, `
		UPDATE runs SET claim = $3, claimed_until = now() + $4::interval
		WHERE id = (
			SELECT id FROM runs
			WHERE status = 'QUEUED' AND pool = $1 AND (cardinality($2::uuid[]) = 0 OR project_id = ANY($2))
			  AND (claim IS NULL OR claimed_until < now())
			ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED
		) RETURNING `+columns, pool, projects, id.New(), claimTTL)
	if errors.Is(err, errs.NotFound) {
		return Run{}, false, nil
	}
	return r, err == nil, err
}

func (s *Store) Release(ctx context.Context, r Run) error {
	_, err := s.db.Exec(ctx, "UPDATE runs SET claim = NULL WHERE id = $1 AND claim = $2", r.ID, r.Claim)
	if err == nil {
		s.Queued.Notify()
	}
	return err
}

// Begin отдаёт забронированный запуск агенту. ok == false значит, что бронь уже
// не действует: запуск пропущен или достался другому.
func (s *Store) Begin(ctx context.Context, r Run, keyID, agent string) (started Run, ok bool, err error) {
	started, err = one(ctx, s.db, `
		UPDATE runs SET status = 'RUNNING', revision = revision + 1, claim = NULL, key_id = $3, agent = $4,
			started_at = now(), lease_until = now() + $5::interval
		WHERE id = $1 AND status = 'QUEUED' AND claim = $2 RETURNING `+columns, r.ID, r.Claim, keyID, agent, LeaseTTL)
	if errors.Is(err, errs.NotFound) {
		return Run{}, false, nil
	}
	return started, err == nil, err
}

func (s *Store) Reject(ctx context.Context, r Run, reason string) error {
	return s.finish(ctx, r.ID, func(_ Run) (change, bool, error) {
		return change{status: Error, reason: reason}, true, nil
	})
}

// Renew продлевает аренду. Запуск, который уже признали потерянным, остаётся
// таким до отчёта: агент работает дальше, а итог всё исправит.
func (s *Store) Renew(ctx context.Context, runID, keyID string) (time.Time, error) {
	var until time.Time
	var status Status
	var owner string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			UPDATE runs SET lease_until = CASE WHEN status = 'RUNNING' AND key_id = $2 THEN now() + $3::interval ELSE lease_until END
			WHERE id = $1 RETURNING coalesce(lease_until, now() + $3::interval), status, key_id`, runID, keyID, LeaseTTL).Scan(&until, &status, &owner)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE agents a SET last_seen_at = now() FROM runs r WHERE r.id = $1 AND r.key_id = $2 AND a.name = r.agent AND a.pool = r.pool", runID, keyID)
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, fmt.Errorf("run %s: %w", runID, errs.NotFound)
	case err != nil:
		return time.Time{}, fmt.Errorf("renew: %w", err)
	case owner != keyID:
		return time.Time{}, notYours(runID)
	case status != Running && status != Lost:
		return time.Time{}, fmt.Errorf("run %s is already %s: %w", runID, status, errs.Conflict)
	}
	return until, nil
}

type Report struct {
	Outcome    v1.Outcome
	ExitCode   int32
	Message    string
	StartedAt  time.Time
	FinishedAt time.Time
}

// Complete записывает итог. Повтор того же отчёта ничего не меняет.
func (s *Store) Complete(ctx context.Context, runID, keyID string, rep Report) error {
	status, reason, err := Conclude(rep.Outcome, rep.ExitCode, rep.Message)
	if err != nil {
		return err
	}
	return s.finish(ctx, runID, func(r Run) (change, bool, error) {
		if r.KeyID != keyID {
			return change{}, false, notYours(runID)
		}
		if r.Status == status {
			return change{}, false, nil
		}
		c := change{status: status, reason: reason}
		started, finished := plausible(*r.StartedAt, time.Now(), rep.StartedAt, rep.FinishedAt)
		c.startedAt, c.finishedAt = &started, &finished
		if rep.Outcome == v1.Outcome_OUTCOME_EXITED {
			c.exitCode = &rep.ExitCode
		}
		return c, true, nil
	})
}

// plausible чинит время с машины, у которой сбиты часы: длительность берём у
// агента, а место на шкале между выдачей и отчётом.
func plausible(taken, now, started, finished time.Time) (time.Time, time.Time) {
	const skew = 5 * time.Second
	if !finished.Before(started) && !started.Before(taken.Add(-skew)) && !finished.After(now.Add(skew)) {
		return started, finished
	}
	took := min(max(finished.Sub(started), 0), now.Sub(taken))
	return taken, taken.Add(took)
}

func notYours(runID string) error {
	return fmt.Errorf("run %s was taken with another key: %w", runID, errs.Denied)
}

// finish запирает запуск, спрашивает decide, что с ним делать, и записывает.
func (s *Store) finish(ctx context.Context, runID string, decide func(Run) (change, bool, error)) error {
	changed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		r, err := one(ctx, tx, "SELECT "+columns+" FROM runs WHERE id = $1 FOR UPDATE", runID)
		if err != nil {
			return err
		}
		c, ok, err := decide(r)
		if err != nil || !ok {
			return err
		}
		changed = true
		_, err = move(ctx, tx, r, c)
		return err
	})
	if err == nil && changed {
		s.Finished.Notify()
	}
	return err
}

func (s *Store) Expire(ctx context.Context) error {
	for _, q := range []struct {
		where string
		args  []any
		c     change
	}{
		{"status = 'RUNNING' AND lease_until < now()", nil, change{status: Lost, reason: "agent stopped responding"}},
		{"status = 'QUEUED' AND created_at < now() - $1::interval AND (claim IS NULL OR claimed_until < now())", []any{queueTTL}, change{status: Skipped, reason: "no agent picked it up in 5 min"}},
	} {
		for {
			found := false
			err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
				r, err := one(ctx, tx, "SELECT "+columns+" FROM runs WHERE "+q.where+" ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED", q.args...)
				if errors.Is(err, errs.NotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				found = true
				_, err = move(ctx, tx, r, q.c)
				return err
			})
			if err != nil {
				return fmt.Errorf("expire runs: %w", err)
			}
			if !found {
				break
			}
			s.Finished.Notify()
		}
	}
	return nil
}

type Agent struct {
	Name       string
	Pool       string
	LastSeenAt time.Time
	Running    int32
}

func (s *Store) SeeAgent(ctx context.Context, name, pool string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO agents (name, pool, last_seen_at) VALUES ($1, $2, now())
		ON CONFLICT (name, pool) DO UPDATE SET last_seen_at = excluded.last_seen_at`, name, pool)
	return err
}

// Agents возвращает агентов из pools. Пустой список значит все.
func (s *Store) Agents(ctx context.Context, pools []string) ([]Agent, error) {
	if pools == nil {
		pools = []string{}
	}
	rows, err := s.db.Query(ctx, `
		SELECT name, pool, last_seen_at,
			(SELECT count(*)::integer FROM runs WHERE status = 'RUNNING' AND agent = a.name AND runs.pool = a.pool)
		FROM agents a WHERE cardinality($1::text[]) = 0 OR pool = ANY($1) ORDER BY pool, name`, pools)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Agent])
}

const (
	keepRuns   = 90 * 24 * time.Hour
	keepAgents = 7 * 24 * time.Hour
	cleanBatch = 5000
)

func (s *Store) Clean(ctx context.Context) error {
	for _, q := range []struct {
		sql  string
		keep time.Duration
	}{
		{"DELETE FROM finished WHERE position IN (SELECT position FROM finished WHERE created_at < now() - $1::interval ORDER BY position LIMIT $2)", keepRuns},
		{"DELETE FROM runs WHERE id IN (SELECT id FROM runs WHERE created_at < now() - $1::interval AND status NOT IN ('QUEUED', 'RUNNING') ORDER BY id LIMIT $2)", keepRuns},
		{"DELETE FROM agents WHERE (name, pool) IN (SELECT name, pool FROM agents WHERE last_seen_at < now() - $1::interval LIMIT $2)", keepAgents},
	} {
		for {
			tag, err := s.db.Exec(ctx, q.sql, q.keep, cleanBatch)
			if err != nil {
				return fmt.Errorf("clean: %w", err)
			}
			if tag.RowsAffected() < cleanBatch {
				break
			}
		}
	}
	return nil
}
