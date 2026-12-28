package event

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/history/internal/live"
)

// Номера полей в oneof Event.kind.
const (
	kindLog  = 17
	kindFile = 19
)

const (
	appendLock = 0x6576656e7473 // "events"
	cleanBatch = 10000
	keepEvents = 14 * 24 * time.Hour
)

type Store struct {
	db  *pgxpool.Pool
	hub *live.Hub
}

func NewStore(db *pgxpool.Pool, hub *live.Hub) *Store { return &Store{db, hub} }

type incoming struct {
	run, project, scenario string
	event                  *v1.Event
}

// Append записывает пачку одной транзакцией. Повтор той же пачки ничего не
// меняет. Порядок событий внутри запуска сохраняется.
func (s *Store) Append(ctx context.Context, batches []*v1.RunEvents) error {
	var in []incoming
	runs := map[string]bool{}
	for _, b := range batches {
		var ids [3]string
		for i, raw := range []string{b.GetRunId(), b.GetProjectId(), b.GetScenarioId()} {
			parsed, err := id.Parse("id", raw)
			if err != nil {
				return fmt.Errorf("batch of run %q has a bad id %q: %w", b.GetRunId(), raw, errs.Invalid)
			}
			ids[i] = parsed
		}
		runs[ids[0]] = true
		for _, e := range b.GetEvents() {
			if e.GetId() == "" || e.GetKind() == nil || e.GetTime().CheckValid() != nil {
				return fmt.Errorf("event %q of run %s has no id, kind or time: %w", e.GetId(), ids[0], errs.Invalid)
			}
			in = append(in, incoming{ids[0], ids[1], ids[2], e})
		}
	}
	if len(in) == 0 {
		return nil
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return write(ctx, tx, in) }); err != nil {
		return fmt.Errorf("append events: %w", err)
	}
	for run := range runs {
		s.hub.Notify(run)
	}
	return nil
}

func write(ctx context.Context, tx pgx.Tx, in []incoming) error {
	// Номера pos выдаются до коммита. Без очереди пишущих читатель живого потока
	// мог бы увидеть событие 8, запомнить его и пропустить 7.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(appendLock)); err != nil {
		return err
	}
	n := len(in)
	runs, projects, scenarios := make([]string, n), make([]string, n), make([]string, n)
	ids, kinds, bodies := make([]string, n), make([]int16, n), make([][]byte, n)
	for i, e := range in {
		body, err := proto.Marshal(e.event)
		if err != nil {
			return err
		}
		runs[i], projects[i], scenarios[i] = e.run, e.project, e.scenario
		ids[i], kinds[i], bodies[i] = e.event.GetId(), kindOf(e.event), body
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO events (run_id, project_id, scenario_id, event_id, kind, body)
		SELECT run, project, scenario, event, kind, body
		FROM unnest($1::uuid[], $2::uuid[], $3::uuid[], $4::text[], $5::smallint[], $6::bytea[])
			WITH ORDINALITY AS t(run, project, scenario, event, kind, body, n)
		ORDER BY n
		ON CONFLICT ON CONSTRAINT events_once DO NOTHING
		RETURNING run_id::text, event_id, pos`, runs, projects, scenarios, ids, kinds, bodies)
	if err != nil {
		return err
	}
	type key struct{ Run, Event string }
	added := map[key]int64{}
	var k key
	var pos int64
	if _, err := pgx.ForEachRow(rows, []any{&k.Run, &k.Event, &pos}, func() error {
		added[k] = pos
		return nil
	}); err != nil {
		return err
	}
	var fresh []incoming
	var positions []int64
	for _, e := range in {
		k := key{e.run, e.event.GetId()}
		if pos, ok := added[k]; ok {
			fresh, positions = append(fresh, e), append(positions, pos)
			delete(added, k) // повтор id внутри самой пачки
		}
	}
	return updateSteps(ctx, tx, fresh, positions)
}

func kindOf(e *v1.Event) int16 {
	m := e.ProtoReflect()
	return int16(m.WhichOneof(m.Descriptor().Oneofs().ByName("kind")).Number())
}

func updateSteps(ctx context.Context, tx pgx.Tx, events []incoming, positions []int64) error {
	steps := map[stepKey]*step{}
	var order []stepKey
	for _, e := range events {
		if k, ok := stepOf(e.run, e.event); ok {
			if _, seen := steps[k]; !seen {
				steps[k] = nil
				order = append(order, k)
			}
		}
	}
	if len(order) == 0 {
		return nil
	}
	runs, milestones, names := make([]string, len(order)), make([]string, len(order)), make([]string, len(order))
	for i, k := range order {
		runs[i], milestones[i], names[i] = k.Run, k.Milestone, k.Step
	}
	rows, err := tx.Query(ctx, `
		SELECT run_id::text, milestone, step, status, started_at, duration_ms, error, first_pos FROM steps
		JOIN unnest($1::uuid[], $2::text[], $3::text[]) AS t(r, m, s) ON run_id = r AND milestone = m AND step = s`, runs, milestones, names)
	if err != nil {
		return err
	}
	var k stepKey
	var known step
	if _, err := pgx.ForEachRow(rows, []any{&k.Run, &k.Milestone, &k.Step, &known.Status, &known.StartedAt, &known.DurationMS, &known.Error, &known.FirstPos}, func() error {
		steps[k] = new(known)
		return nil
	}); err != nil {
		return err
	}
	for i, e := range events {
		if k, ok := stepOf(e.run, e.event); ok {
			steps[k] = apply(steps[k], e.event, positions[i])
		}
	}
	statuses, failures := make([]string, len(order)), make([]string, len(order))
	starts, durations, first := make([]time.Time, len(order)), make([]int32, len(order)), make([]int64, len(order))
	for i, k := range order {
		s := steps[k]
		statuses[i], starts[i], durations[i], failures[i], first[i] = s.Status, s.StartedAt, s.DurationMS, s.Error, s.FirstPos
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO steps (run_id, milestone, step, status, started_at, duration_ms, error, first_pos)
		SELECT * FROM unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::timestamptz[], $6::integer[], $7::text[], $8::bigint[])
		ON CONFLICT (run_id, milestone, step) DO UPDATE
		SET status = excluded.status, started_at = excluded.started_at, duration_ms = excluded.duration_ms, error = excluded.error`,
		runs, milestones, names, statuses, starts, durations, failures, first)
	return err
}

type Stored struct {
	Pos   int64
	Event *v1.Event
}

func (s *Store) After(ctx context.Context, run string, pos int64, limit int) ([]Stored, error) {
	return s.read(ctx, "SELECT pos, body FROM events WHERE run_id = $1 AND pos > $2 ORDER BY pos LIMIT $3", run, pos, limit)
}

func (s *Store) Logs(ctx context.Context, run string, pos int64, limit int) ([]Stored, error) {
	return s.read(ctx, "SELECT pos, body FROM events WHERE run_id = $1 AND pos > $2 AND kind = $4 ORDER BY pos LIMIT $3", run, pos, limit, kindLog)
}

func (s *Store) Files(ctx context.Context, run string) ([]Stored, error) {
	return s.read(ctx, "SELECT pos, body FROM events WHERE run_id = $1 AND kind = $2 ORDER BY pos", run, kindFile)
}

func (s *Store) read(ctx context.Context, sql string, args ...any) ([]Stored, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stored, error) {
		out := Stored{Event: new(v1.Event)}
		var body []byte
		if err := row.Scan(&out.Pos, &body); err != nil {
			return out, err
		}
		return out, proto.Unmarshal(body, out.Event)
	})
}

// Clean удаляет события старше двух недель. pos растёт вместе со временем,
// поэтому старые всегда в начале и отдельный индекс по времени не нужен.
func (s *Store) Clean(ctx context.Context) error {
	for {
		tag, err := s.db.Exec(ctx, `DELETE FROM events
			WHERE pos IN (SELECT pos FROM events ORDER BY pos LIMIT $2) AND created_at < now() - $1::interval`, keepEvents, cleanBatch)
		if err != nil {
			return fmt.Errorf("clean events: %w", err)
		}
		if tag.RowsAffected() < cleanBatch {
			return nil
		}
	}
}
