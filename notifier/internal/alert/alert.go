package alert

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/notifier/internal/channel"
)

type Details struct {
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at"`
	InARow     int       `json:"in_a_row,omitempty"`
	Since      time.Time `json:"since"`
}

type Store struct {
	db      *pgxpool.Pool
	Created *wake.Signal
}

func NewStore(db *pgxpool.Pool, created *wake.Signal) *Store { return &Store{db, created} }

func (s *Store) Position(ctx context.Context) (int64, error) {
	var p int64
	err := s.db.QueryRow(ctx, "SELECT position FROM cursor").Scan(&p)
	return p, err
}

func failed(s v1.RunStatus) bool {
	switch s {
	case v1.RunStatus_RUN_STATUS_FAILED, v1.RunStatus_RUN_STATUS_TIMED_OUT, v1.RunStatus_RUN_STATUS_ERROR, v1.RunStatus_RUN_STATUS_LOST:
		return true
	default:
		return false
	}
}

// Apply реализует finished.Reader. Позиция, решение и отправки записываются одной
// транзакцией, поэтому тревога не теряется и не удваивается, где бы процесс ни
// упал.
func (s *Store) Apply(ctx context.Context, position int64, r *v1.Run) error {
	created := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Строка курсора заодно не даёт двум экземплярам решать одновременно.
		var done int64
		if err := tx.QueryRow(ctx, "SELECT position FROM cursor FOR UPDATE").Scan(&done); err != nil {
			return err
		}
		if position <= done {
			return nil
		}
		// Пропущенный запуск ничего не говорит о сервисе, а запуск вручную человек
		// видит и сам.
		if r.GetScheduleId() != "" && r.GetStatus() != v1.RunStatus_RUN_STATUS_SKIPPED {
			var err error
			if created, err = s.react(ctx, tx, r); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE cursor SET position = $1", position)
		return err
	})
	if err != nil {
		return fmt.Errorf("handle result of run %s: %w", r.GetId(), err)
	}
	if created {
		s.Created.Notify()
	}
	return nil
}

func (s *Store) react(ctx context.Context, tx pgx.Tx, r *v1.Run) (created bool, err error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO results AS old (run_id, schedule_id, scheduled_at, failed, revision) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (run_id) DO UPDATE SET failed = excluded.failed, revision = excluded.revision WHERE old.revision < excluded.revision`,
		r.GetId(), r.GetScheduleId(), r.GetScheduledAt().AsTime(), failed(r.GetStatus()), r.GetRevision())
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	history, err := s.history(ctx, tx, r.GetScheduleId())
	if err != nil {
		return false, err
	}
	// Канал не должен узнавать о том, что случилось до его появления.
	rows, err := tx.Query(ctx, `
		SELECT c.id::text, c.failure_threshold, i.since FROM channels c
		LEFT JOIN incidents i ON i.channel_id = c.id AND i.schedule_id = $2
		WHERE c.project_id = $1 AND c.enabled AND c.created_at <= $3`, r.GetProjectId(), r.GetScheduleId(), r.GetFinishedAt().AsTime())
	if err != nil {
		return false, err
	}
	type listener struct {
		Channel   string
		Threshold int
		Since     *time.Time
	}
	listeners, err := pgx.CollectRows(rows, pgx.RowToStructByPos[listener])
	if err != nil {
		return false, err
	}
	for _, l := range listeners {
		action, streak := Decide(history, l.Threshold, l.Since != nil)
		if action == Nothing {
			continue
		}
		details := Details{Status: r.GetStatus().String()[len("RUN_STATUS_"):], Reason: r.GetReason(), FinishedAt: r.GetFinishedAt().AsTime(), InARow: streak}
		if r.GetStartedAt() != nil {
			details.StartedAt = r.GetStartedAt().AsTime()
		}
		if action == Failure {
			details.Since = history[streak-1].ScheduledAt
			_, err = tx.Exec(ctx, "INSERT INTO incidents (channel_id, schedule_id, since) VALUES ($1, $2, $3)", l.Channel, r.GetScheduleId(), details.Since)
		} else {
			details.Since = *l.Since
			_, err = tx.Exec(ctx, "DELETE FROM incidents WHERE channel_id = $1 AND schedule_id = $2", l.Channel, r.GetScheduleId())
		}
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO deliveries (id, project_id, channel_id, schedule_id, scenario_id, run_id, kind, details)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT ON CONSTRAINT deliveries_once DO NOTHING`,
			id.New(), r.GetProjectId(), l.Channel, r.GetScheduleId(), r.GetScenarioId(), r.GetId(), action, details); err != nil {
			return false, err
		}
		created = true
	}
	return created, nil
}

func (s *Store) history(ctx context.Context, tx pgx.Tx, schedule string) ([]Result, error) {
	rows, err := tx.Query(ctx, `
		SELECT run_id::text, scheduled_at, failed FROM results WHERE schedule_id = $1
		ORDER BY scheduled_at DESC, run_id DESC LIMIT $2`, schedule, channel.MaxThreshold)
	if err != nil {
		return nil, err
	}
	history, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Result])
	if err != nil || len(history) < channel.MaxThreshold {
		return history, err
	}
	_, err = tx.Exec(ctx, "DELETE FROM results WHERE schedule_id = $1 AND scheduled_at < $2", schedule, history[len(history)-1].ScheduledAt)
	return history, err
}
