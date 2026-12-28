package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/wake"
)

const (
	// LeaseTTL: столько живёт запуск без продления, потом он LOST.
	LeaseTTL = time.Minute
	// claimTTL: бронь на время похода в control за секретами.
	claimTTL = 10 * time.Second
	// queueTTL: сколько запуск ждёт агента. Вчерашняя проверка никому не нужна.
	queueTTL = 5 * time.Minute

	maxReason = 500
)

type Run struct {
	ID          string
	ProjectID   string
	ScenarioID  string
	ScheduleID  *string // nil у запуска вручную
	RequestID   string
	Pool        string
	Status      Status
	Revision    int32
	Reason      string
	ScheduledAt time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
	ExitCode    *int32
	Agent       string
	KeyID       string
	Claim       *string
}

const columns = `id::text, project_id::text, scenario_id::text, schedule_id::text, request_id, pool, status, revision,
	reason, scheduled_at, started_at, finished_at, exit_code, agent, key_id, claim::text`

func (r Run) ToProto() *v1.Run {
	out := &v1.Run{
		Id: r.ID, ProjectId: r.ProjectID, ScenarioId: r.ScenarioID, Pool: r.Pool, Status: protoStatus[r.Status],
		Revision: r.Revision, Reason: r.Reason, ScheduledAt: timestamppb.New(r.ScheduledAt), ExitCode: r.ExitCode, Agent: r.Agent,
	}
	if r.ScheduleID != nil {
		out.ScheduleId = *r.ScheduleID
	}
	if r.StartedAt != nil {
		out.StartedAt = timestamppb.New(*r.StartedAt)
	}
	if r.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*r.FinishedAt)
	}
	return out
}

type Store struct {
	db *pgxpool.Pool

	Queued, Finished wake.Signal
}

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

// Create записывает запуск внутри чужой транзакции. Завершённый сразу, то есть
// пропущенный, попадает и в журнал.
func Create(ctx context.Context, tx pgx.Tx, r Run) (Run, error) {
	r, err := one(ctx, tx, `
		INSERT INTO runs (id, project_id, scenario_id, schedule_id, request_id, pool, status, reason, scheduled_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, CASE WHEN $7 = 'SKIPPED' THEN now() END) RETURNING `+columns,
		id.New(), r.ProjectID, r.ScenarioID, r.ScheduleID, r.RequestID, r.Pool, r.Status, r.Reason, r.ScheduledAt)
	if err != nil || r.Status.Active() {
		return r, err
	}
	return r, journal(ctx, tx, r)
}

// ActiveOf возвращает живой запуск расписания и запирает его. Нет такого: nil.
func ActiveOf(ctx context.Context, tx pgx.Tx, scheduleID string) (*Run, error) {
	r, err := one(ctx, tx, "SELECT "+columns+" FROM runs WHERE schedule_id = $1 AND status IN ('QUEUED', 'RUNNING') FOR UPDATE", scheduleID)
	if errors.Is(err, errs.NotFound) {
		return nil, nil
	}
	return &r, err
}

// change описывает смену статуса. Пустые поля остаются прежними.
type change struct {
	status     Status
	reason     string
	startedAt  *time.Time
	finishedAt *time.Time
	exitCode   *int32
}

func Skip(ctx context.Context, tx pgx.Tx, r Run, reason string) error {
	_, err := move(ctx, tx, r, change{status: Skipped, reason: reason})
	return err
}

// move меняет статус запертого запуска и пишет его в журнал. Единственное
// место, где запуск завершается.
func move(ctx context.Context, tx pgx.Tx, r Run, c change) (Run, error) {
	if !r.Status.CanBecome(c.status) {
		return Run{}, fmt.Errorf("run %s is %s and cannot become %s: %w", r.ID, r.Status, c.status, errs.Conflict)
	}
	r, err := one(ctx, tx, `
		UPDATE runs SET status = $2, reason = $3, revision = revision + 1, claim = NULL, lease_until = NULL,
			started_at = coalesce($4, started_at), finished_at = coalesce($5, now()), exit_code = $6
		WHERE id = $1 RETURNING `+columns,
		r.ID, c.status, shorten(c.reason), c.startedAt, c.finishedAt, c.exitCode)
	if err != nil {
		return Run{}, err
	}
	return r, journal(ctx, tx, r)
}

const journalLock = 0x63616e617279 // "canary"

// journal дописывает снимок запуска в журнал. Номера из последовательности
// выдаются до коммита, поэтому без общей блокировки читатель мог бы увидеть
// запись 8, запомнить её и навсегда пропустить 7, которая закоммитится позже.
// Берут эту блокировку последней, после строки запуска, и сразу коммитят.
func journal(ctx context.Context, tx pgx.Tx, r Run) error {
	raw, err := proto.Marshal(r.ToProto())
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(journalLock)); err != nil {
		return fmt.Errorf("lock journal: %w", err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO finished (run) VALUES ($1)", raw); err != nil {
		return fmt.Errorf("write journal: %w", err)
	}
	return nil
}

type Record struct {
	Position int64
	Run      []byte
}

func (s *Store) Journal(ctx context.Context, position int64, limit int) ([]Record, error) {
	rows, err := s.db.Query(ctx, "SELECT position, run FROM finished WHERE position > $1 ORDER BY position LIMIT $2", position, limit)
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Record])
}

// Start ставит в очередь запуск вручную. Повтор с тем же requestID возвращает
// прежний запуск.
func (s *Store) Start(ctx context.Context, projectID, scenarioID, pool, requestID string) (Run, error) {
	var out Run
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		out, err = Create(ctx, tx, Run{
			ProjectID: projectID, ScenarioID: scenarioID, RequestID: requestID, Pool: pool, Status: Queued, ScheduledAt: time.Now(),
		})
		return err
	})
	if pg.IsUnique(err, "runs_request") {
		out, err = one(ctx, s.db, "SELECT "+columns+" FROM runs WHERE project_id = $1 AND request_id = $2", projectID, requestID)
		if err == nil && (out.ScenarioID != scenarioID || out.Pool != pool) {
			return Run{}, fmt.Errorf("request_id %q was already used for another run: %w", requestID, errs.Conflict)
		}
		return out, err
	}
	if err == nil {
		s.Queued.Notify()
	}
	return out, err
}

func (s *Store) Get(ctx context.Context, runID string) (Run, error) {
	return one(ctx, s.db, "SELECT "+columns+" FROM runs WHERE id = $1", runID)
}

// Filter отбирает запуски для списка. Пустые поля ничего не ограничивают.
type Filter struct {
	ProjectID  string
	ScenarioID *string
	Statuses   []Status
	Before     *string // id последней записи прошлой страницы
	Limit      int
}

func (s *Store) List(ctx context.Context, f Filter) ([]Run, error) {
	if f.Statuses == nil {
		f.Statuses = []Status{}
	}
	rows, err := s.db.Query(ctx, "SELECT "+columns+` FROM runs
		WHERE project_id = $1 AND ($2::uuid IS NULL OR scenario_id = $2)
		  AND (cardinality($3::text[]) = 0 OR status = ANY($3)) AND ($4::uuid IS NULL OR id < $4)
		ORDER BY id DESC LIMIT $5`, f.ProjectID, f.ScenarioID, f.Statuses, f.Before, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Run])
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func one(ctx context.Context, q querier, sql string, args ...any) (Run, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return Run{}, fmt.Errorf("run: %w", err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, fmt.Errorf("run: %w", errs.NotFound)
	}
	if err != nil {
		return Run{}, fmt.Errorf("run: %w", err)
	}
	return r, nil
}

func shorten(s string) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "?")
	if len(s) <= maxReason {
		return s
	}
	s = s[:maxReason]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "..."
}
