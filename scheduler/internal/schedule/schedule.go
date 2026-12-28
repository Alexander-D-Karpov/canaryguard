package schedule

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/valid"
	"go.akarpov.ru/canaryguard/scheduler/internal/run"
)

type Schedule struct {
	ID             string
	ProjectID      string
	ScenarioID     string
	Cron           string
	Timezone       string
	Pool           string
	Enabled        bool
	DisabledReason string
	NextRunAt      time.Time
}

const columns = "id::text, project_id::text, scenario_id::text, cron, timezone, pool, enabled, disabled_reason, next_run_at"

type Store struct {
	db   *pgxpool.Pool
	runs *run.Store
}

func NewStore(db *pgxpool.Pool, runs *run.Store) *Store { return &Store{db, runs} }

// Create заводит расписание. Первый срок считается от текущего момента.
func (s *Store) Create(ctx context.Context, projectID, scenarioID, pool string, t Timing) (Schedule, error) {
	if err := valid.Pool(pool); err != nil {
		return Schedule{}, err
	}
	return one(ctx, s.db, `INSERT INTO schedules (id, project_id, scenario_id, cron, timezone, pool, next_run_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+columns,
		id.New(), projectID, scenarioID, t.Cron, t.Timezone, pool, t.Next(time.Now()))
}

func (s *Store) Get(ctx context.Context, scheduleID string) (Schedule, error) {
	return one(ctx, s.db, "SELECT "+columns+" FROM schedules WHERE id = $1", scheduleID)
}

func (s *Store) List(ctx context.Context, projectID string, scenarioID *string) ([]Schedule, error) {
	rows, err := s.db.Query(ctx, "SELECT "+columns+` FROM schedules
		WHERE project_id = $1 AND ($2::uuid IS NULL OR scenario_id = $2) ORDER BY id`, projectID, scenarioID)
	if err != nil {
		return nil, fmt.Errorf("list schedules: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Schedule])
}

func (s *Store) Update(ctx context.Context, scheduleID, pool string, enabled bool, t Timing) (Schedule, error) {
	if err := valid.Pool(pool); err != nil {
		return Schedule{}, err
	}
	return one(ctx, s.db, `UPDATE schedules SET cron = $2, timezone = $3, pool = $4, enabled = $5, next_run_at = $6,
			disabled_reason = CASE WHEN $5 THEN '' ELSE disabled_reason END
		WHERE id = $1 RETURNING `+columns, scheduleID, t.Cron, t.Timezone, pool, enabled, t.Next(time.Now()))
}

// Delete удаляет расписание. Уже начатый запуск доработает, ожидающий пропадёт
// из очереди.
func (s *Store) Delete(ctx context.Context, scheduleID string) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM schedules WHERE id = $1", scheduleID)
		if err != nil {
			return fmt.Errorf("delete schedule: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("schedule %s: %w", scheduleID, errs.NotFound)
		}
		active, err := run.ActiveOf(ctx, tx, scheduleID)
		if err != nil || active == nil || active.Status != run.Queued {
			return err
		}
		return run.Skip(ctx, tx, *active, "schedule was deleted")
	})
	if err == nil {
		s.runs.Finished.Notify()
	}
	return err
}

func (s *Store) DisableScenario(ctx context.Context, scenarioID, reason string) error {
	_, err := s.db.Exec(ctx, "UPDATE schedules SET enabled = false, disabled_reason = $2 WHERE scenario_id = $1 AND enabled", scenarioID, reason)
	if err != nil {
		return fmt.Errorf("disable schedules: %w", err)
	}
	return nil
}

// Tick обрабатывает все наступившие сроки. Каждое расписание в своей
// транзакции: вместе они могли бы встать в тупик с отчётом агента, потому что
// оба берут строку запуска и блокировку журнала.
func (s *Store) Tick(ctx context.Context) error {
	for {
		fired, err := s.tickOne(ctx)
		if err != nil {
			return fmt.Errorf("tick: %w", err)
		}
		if !fired {
			return nil
		}
		s.runs.Queued.Notify()
		s.runs.Finished.Notify()
	}
}

func (s *Store) tickOne(ctx context.Context) (fired bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		sch, err := one(ctx, tx, "SELECT "+columns+` FROM schedules
			WHERE enabled AND next_run_at <= now() ORDER BY next_run_at LIMIT 1 FOR UPDATE SKIP LOCKED`)
		if errors.Is(err, errs.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		fired = true
		t, err := ParseTiming(sch.Cron, sch.Timezone)
		if err != nil {
			// Такое расписание не могло сохраниться, но одна испорченная строка не
			// должна останавливать остальные.
			_, err := tx.Exec(ctx, "UPDATE schedules SET enabled = false, disabled_reason = $2 WHERE id = $1", sch.ID, err.Error())
			return err
		}
		now := time.Now()
		next := run.Run{
			ProjectID: sch.ProjectID, ScenarioID: sch.ScenarioID, ScheduleID: &sch.ID, Pool: sch.Pool,
			Status: run.Queued, ScheduledAt: t.lastDue(sch.NextRunAt, now),
		}
		active, err := run.ActiveOf(ctx, tx, sch.ID)
		if err != nil {
			return err
		}
		switch {
		case active == nil:
		case active.Status == run.Running:
			next.Status, next.Reason = run.Skipped, "previous run is still going"
		default:
			if err := run.Skip(ctx, tx, *active, "not picked up before the next run"); err != nil {
				return err
			}
		}
		if _, err := run.Create(ctx, tx, next); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE schedules SET next_run_at = $2 WHERE id = $1", sch.ID, t.Next(now))
		return err
	})
	return fired, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func one(ctx context.Context, q querier, sql string, args ...any) (Schedule, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return Schedule{}, fmt.Errorf("schedule: %w", err)
	}
	sch, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Schedule])
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, fmt.Errorf("schedule: %w", errs.NotFound)
	}
	if err != nil {
		return Schedule{}, fmt.Errorf("schedule: %w", err)
	}
	return sch, nil
}
