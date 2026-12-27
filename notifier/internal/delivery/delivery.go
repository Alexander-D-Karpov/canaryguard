package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/notifier/internal/alert"
)

const (
	// lease: столько отправка занята одним работником. Больше, чем ждём ответ
	// получателя.
	lease = time.Minute
	keep  = 30 * 24 * time.Hour
)

type Delivery struct {
	ID            string
	ProjectID     string
	ChannelID     string
	ScenarioID    string
	Scenario      string
	RunID         string
	Kind          string
	Status        string
	Details       alert.Details
	Attempts      int32
	LastError     string
	CreatedAt     time.Time
	NextAttemptAt time.Time
}

const columns = `d.id::text, d.project_id::text, d.channel_id::text, d.scenario_id::text, d.scenario_name, d.run_id::text, d.kind, d.status,
	d.details, d.attempts, d.last_error, d.created_at, d.next_attempt_at`

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db} }

// Claim берёт отправку, которой пора, и занимает её на минуту: если процесс
// упадёт, её возьмёт другой. Сообщение о восстановлении ждёт, пока решится
// судьба тревоги, иначе они пришли бы не по порядку. Каналы из busy пропускает.
func (s *Store) Claim(ctx context.Context, busy []string) (Delivery, bool, error) {
	if busy == nil {
		busy = []string{} // nil стал бы NULL, а сравнение с ним не проходит никто
	}
	rows, err := s.db.Query(ctx, `
		UPDATE deliveries d SET attempts = attempts + 1, next_attempt_at = now() + $1::interval
		WHERE id = (
			SELECT id FROM deliveries p WHERE status = 'PENDING' AND next_attempt_at <= now() AND channel_id <> ALL ($2::uuid[]) AND NOT EXISTS (
				SELECT 1 FROM deliveries e WHERE e.channel_id = p.channel_id AND e.schedule_id = p.schedule_id AND e.status = 'PENDING' AND e.id < p.id)
			ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+columns, lease, busy)
	if err != nil {
		return Delivery{}, false, fmt.Errorf("claim delivery: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Delivery])
	if err != nil || len(found) == 0 {
		return Delivery{}, false, err
	}
	return found[0], true, nil
}

type Result struct {
	Status    string // PENDING, SENT, FAILED
	LastError string
	RetryIn   time.Duration
}

// Save записывает, чем кончилась попытка. Имя сценария сохраняем вместе с ней,
// чтобы журнал читался и после удаления сценария.
func (s *Store) Save(ctx context.Context, d Delivery, r Result) error {
	_, err := s.db.Exec(ctx, `
		UPDATE deliveries SET status = $2, last_error = $3, next_attempt_at = now() + $4::interval, scenario_name = $5 WHERE id = $1 AND attempts = $6`,
		d.ID, r.Status, r.LastError, r.RetryIn, d.Scenario, d.Attempts)
	if err != nil {
		return fmt.Errorf("save delivery: %w", err)
	}
	return nil
}

func (s *Store) List(ctx context.Context, projectID, before string, limit int) ([]Delivery, error) {
	rows, err := s.db.Query(ctx, "SELECT "+columns+` FROM deliveries d
		WHERE project_id = $1 AND ($2 = '' OR id < nullif($2, '')::uuid) ORDER BY id DESC LIMIT $3`, projectID, before, limit)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Delivery])
}

func (s *Store) Clean(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "DELETE FROM deliveries WHERE status <> 'PENDING' AND created_at < now() - $1::interval", keep)
	return err
}
