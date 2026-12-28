// Package result хранит итоги запусков из потока scheduler и показывает шаги с
// их учётом.
package result

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/history/internal/live"
)

const (
	keep       = 90 * 24 * time.Hour
	cleanBatch = 5000
)

type Store struct {
	db  *pgxpool.Pool
	hub *live.Hub
}

func NewStore(db *pgxpool.Pool, hub *live.Hub) *Store { return &Store{db, hub} }

func (s *Store) Position(ctx context.Context) (int64, error) {
	var p int64
	err := s.db.QueryRow(ctx, "SELECT position FROM cursor").Scan(&p)
	return p, err
}

// Apply реализует finished.Reader: записывает итог и позицию потока вместе.
// Более старая версия запуска новую не затрёт.
func (s *Store) Apply(ctx context.Context, position int64, r *v1.Run) error {
	body, err := proto.Marshal(r)
	if err != nil {
		return err
	}
	var started *time.Time
	finished, took := r.GetFinishedAt().AsTime(), int64(0)
	if r.GetStartedAt() != nil {
		started = new(r.GetStartedAt().AsTime())
		took = min(max(finished.Sub(*started).Milliseconds(), 0), math.MaxInt32)
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO runs AS old (id, project_id, scenario_id, status, revision, reason, started_at, finished_at, duration_ms, body)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (id) DO UPDATE SET status = excluded.status, revision = excluded.revision, reason = excluded.reason,
				started_at = excluded.started_at, finished_at = excluded.finished_at, duration_ms = excluded.duration_ms, body = excluded.body
			WHERE old.revision < excluded.revision`,
			r.GetId(), r.GetProjectId(), r.GetScenarioId(), statusName(r.GetStatus()), r.GetRevision(), r.GetReason(), started, finished, took, body); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE cursor SET position = $1 WHERE position < $1", position)
		return err
	})
	if err != nil {
		return fmt.Errorf("save result of run %s: %w", r.GetId(), err)
	}
	s.hub.Notify(r.GetId())
	return nil
}

func statusName(s v1.RunStatus) string { return strings.TrimPrefix(s.String(), "RUN_STATUS_") }

func StatusFromName(s string) v1.RunStatus {
	return v1.RunStatus(v1.RunStatus_value["RUN_STATUS_"+s])
}

// Get возвращает итог запуска или nil, если он ещё не закончился.
func (s *Store) Get(ctx context.Context, run string) (*v1.Run, error) {
	var body []byte
	err := s.db.QueryRow(ctx, "SELECT body FROM runs WHERE id = $1", run).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read result: %w", err)
	}
	r := new(v1.Run)
	return r, proto.Unmarshal(body, r)
}

// ProjectOf возвращает проект запуска. Пусто, если о запуске ещё ничего не
// известно: ни события, ни итога.
func (s *Store) ProjectOf(ctx context.Context, run string) (string, error) {
	var project string
	err := s.db.QueryRow(ctx, `SELECT project_id::text FROM runs WHERE id = $1
		UNION ALL (SELECT project_id::text FROM events WHERE run_id = $1 LIMIT 1) LIMIT 1`, run).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read project of run: %w", err)
	}
	return project, nil
}

type Step struct {
	Milestone  string
	Name       string
	Status     string
	StartedAt  time.Time
	DurationMS int32
	Error      string
}

// Steps возвращает шаги в порядке начала. Если запуск кончился плохо, а шаг так
// и не ответил, значит, на нём всё и остановилось: показываем его упавшим с
// причиной запуска. В таблице он остаётся RUNNING, поэтому после исправления
// итога или опоздавшего события картина станет верной сама.
func (s *Store) Steps(ctx context.Context, run string) ([]Step, error) {
	rows, err := s.db.Query(ctx, `
		SELECT milestone, step,
			CASE WHEN stuck THEN 'FAILED' ELSE s.status END, s.started_at,
			CASE WHEN stuck THEN least(greatest(extract(epoch FROM r.finished_at - s.started_at) * 1000, 0), 2147483647)::integer ELSE s.duration_ms END,
			CASE WHEN stuck THEN r.reason ELSE s.error END
		FROM steps s LEFT JOIN runs r ON r.id = s.run_id
		CROSS JOIN LATERAL (SELECT coalesce(s.status = 'RUNNING' AND r.status <> 'PASSED', false) AS stuck) x
		WHERE s.run_id = $1 ORDER BY s.started_at, s.first_pos`, run)
	if err != nil {
		return nil, fmt.Errorf("list steps: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Step])
}

// Clean удаляет итоги и шаги старше 90 дней. Время зашито в сам id запуска.
func (s *Store) Clean(ctx context.Context) error {
	oldest := idAt(time.Now().Add(-keep))
	for _, sql := range []string{
		"DELETE FROM steps WHERE ctid IN (SELECT ctid FROM steps WHERE run_id < $1 LIMIT $2)",
		"DELETE FROM runs WHERE id IN (SELECT id FROM runs WHERE id < $1 LIMIT $2)",
	} {
		for {
			tag, err := s.db.Exec(ctx, sql, oldest, cleanBatch)
			if err != nil {
				return fmt.Errorf("clean results: %w", err)
			}
			if tag.RowsAffected() < cleanBatch {
				break
			}
		}
	}
	return nil
}

func idAt(t time.Time) string {
	var u uuid.UUID
	ms := t.UnixMilli()
	for i := range 6 {
		u[i] = byte(ms >> (40 - 8*i))
	}
	u[6], u[8] = 0x70, 0x80
	return u.String()
}
