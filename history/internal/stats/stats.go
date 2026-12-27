package stats

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db} }

// Tally говорит, сколько запусков чем кончилось. В Excluded запуски, которые
// ничего не говорят о проверяемом сервисе: ERROR, LOST и SKIPPED.
type Tally struct{ Passed, Failed, TimedOut, Excluded int32 }

// Ratio это доступность. nil, если делить не на что.
func (t Tally) Ratio() *float64 {
	counted := t.Passed + t.Failed + t.TimedOut
	if counted == 0 {
		return nil
	}
	return new(float64(t.Passed) / float64(counted))
}

func (t *Tally) add(o Tally) {
	t.Passed, t.Failed, t.TimedOut, t.Excluded = t.Passed+o.Passed, t.Failed+o.Failed, t.TimedOut+o.TimedOut, t.Excluded+o.Excluded
}

const tally = `
	count(*) FILTER (WHERE status = 'PASSED')::integer,
	count(*) FILTER (WHERE status = 'FAILED')::integer,
	count(*) FILTER (WHERE status = 'TIMED_OUT')::integer,
	count(*) FILTER (WHERE status NOT IN ('PASSED', 'FAILED', 'TIMED_OUT'))::integer`

// bucket это номер отрезка, в который попал конец запуска. $2 начало окна,
// $4 длина отрезка в секундах.
const bucket = "floor(extract(epoch FROM r.finished_at - $2) / $4)::integer"

type SLA struct {
	Total   Tally
	Buckets [Buckets]Tally
}

func (s *Store) SLA(ctx context.Context, scenario string, w Window) (SLA, error) {
	rows, err := s.db.Query(ctx, "SELECT "+bucket+","+tally+` FROM runs r
		WHERE scenario_id = $1 AND finished_at >= $2 AND finished_at < $3 GROUP BY 1`,
		scenario, w.Start, w.End, w.Bucket().Seconds())
	if err != nil {
		return SLA{}, fmt.Errorf("sla: %w", err)
	}
	var out SLA
	var i int
	var t Tally
	_, err = pgx.ForEachRow(rows, []any{&i, &t.Passed, &t.Failed, &t.TimedOut, &t.Excluded}, func() error {
		out.Buckets[i] = t
		out.Total.add(t)
		return nil
	})
	if err != nil {
		return SLA{}, fmt.Errorf("sla: %w", err)
	}
	return out, nil
}

type Latency struct{ P50, P95, P99 float64 }

// Point это показатели за отрезок. Latency nil, если успешных не было.
type Point struct {
	Latency        *Latency
	Passed, Failed int32
}

type Series struct {
	Milestone, Step string
	Total           Point
	Buckets         [Buckets]Point
}

const percentiles = `percentile_cont(ARRAY[0.5, 0.95, 0.99]) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE status = 'PASSED'),
	count(*) FILTER (WHERE status = 'PASSED')::integer, count(*) FILTER (WHERE status <> 'PASSED')::integer`

// Steps считает время и сбои всего запуска и каждого шага. Время только по
// успешным: упавший по таймауту шаг показал бы длину таймаута. Запуски, которые
// не говорят о сервисе, не учитываются вместе со своими шагами.
func (s *Store) Steps(ctx context.Context, scenario string, w Window) (run Series, steps []Series, err error) {
	args := []any{scenario, w.Start, w.End, w.Bucket().Seconds()}
	const counted = `r.scenario_id = $1 AND r.finished_at >= $2 AND r.finished_at < $3 AND r.status IN ('PASSED', 'FAILED', 'TIMED_OUT')`

	rows, err := s.db.Query(ctx, `
		SELECT b, `+percentiles+`
		FROM (SELECT `+bucket+` AS b, duration_ms, status FROM runs r WHERE `+counted+`) t
		GROUP BY GROUPING SETS ((), (b))`, args...)
	if err != nil {
		return Series{}, nil, fmt.Errorf("run stats: %w", err)
	}
	var row struct {
		bucket         *int
		milestone      string
		step           string
		latency        []float64
		passed, failed int32
	}
	put := func(to *Series) error {
		p := Point{Passed: row.passed, Failed: row.failed}
		if len(row.latency) == 3 {
			p.Latency = &Latency{row.latency[0], row.latency[1], row.latency[2]}
		}
		if row.bucket == nil {
			to.Total = p
		} else {
			to.Buckets[*row.bucket] = p
		}
		row.latency = nil
		return nil
	}
	if _, err = pgx.ForEachRow(rows, []any{&row.bucket, &row.latency, &row.passed, &row.failed}, func() error { return put(&run) }); err != nil {
		return Series{}, nil, fmt.Errorf("run stats: %w", err)
	}

	// Шаг, который не ответил в неудачном запуске, считается упавшим.
	rows, err = s.db.Query(ctx, `
		SELECT b, milestone, step, `+percentiles+`
		FROM (
			SELECT `+bucket+` AS b, s.milestone, s.step, s.duration_ms, s.started_at - r.started_at AS shift,
				CASE WHEN s.status = 'RUNNING' AND r.status <> 'PASSED' THEN 'FAILED' ELSE s.status END AS status
			FROM runs r JOIN steps s ON s.run_id = r.id WHERE `+counted+`
		) t WHERE status <> 'RUNNING'
		GROUP BY GROUPING SETS ((milestone, step), (milestone, step, b))
		ORDER BY b NULLS FIRST, avg(shift), milestone, step`, args...)
	if err != nil {
		return Series{}, nil, fmt.Errorf("step stats: %w", err)
	}
	// Сначала идут строки без отрезка, по одной на шаг и в порядке выполнения.
	index := map[[2]string]int{}
	_, err = pgx.ForEachRow(rows, []any{&row.bucket, &row.milestone, &row.step, &row.latency, &row.passed, &row.failed}, func() error {
		key := [2]string{row.milestone, row.step}
		if row.bucket == nil {
			index[key] = len(steps)
			steps = append(steps, Series{Milestone: row.milestone, Step: row.step})
		}
		return put(&steps[index[key]])
	})
	if err != nil {
		return Series{}, nil, fmt.Errorf("step stats: %w", err)
	}
	return run, steps, nil
}

const RecentRuns = 60

type Run struct {
	ID         string
	Status     string
	DurationMS int32
	FinishedAt time.Time
	Reason     string
}

type Health struct {
	Scenario string
	Tally    Tally
	P95      *float64
	Recent   []Run // старые слева
}

// Overview возвращает состояние всех сценариев проекта, у которых были запуски.
// Два запроса на весь проект, сколько бы сценариев в нём ни было.
func (s *Store) Overview(ctx context.Context, project string, w Window) ([]Health, error) {
	// Рекурсия прыгает по индексу от сценария к сценарию. Простой DISTINCT
	// прочитал бы все запуски проекта за 90 дней.
	const scenarios = `
		WITH RECURSIVE ids AS (
			(SELECT scenario_id FROM runs WHERE project_id = $1 ORDER BY scenario_id LIMIT 1)
			UNION ALL
			SELECT (SELECT scenario_id FROM runs WHERE project_id = $1 AND scenario_id > ids.scenario_id ORDER BY scenario_id LIMIT 1)
			FROM ids WHERE ids.scenario_id IS NOT NULL
		)`
	rows, err := s.db.Query(ctx, scenarios+`
		SELECT ids.scenario_id::text, t.* FROM ids CROSS JOIN LATERAL (
			SELECT `+tally+`, percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE status = 'PASSED')
			FROM runs WHERE scenario_id = ids.scenario_id AND finished_at >= $2 AND finished_at < $3
		) t WHERE ids.scenario_id IS NOT NULL ORDER BY ids.scenario_id`, project, w.Start, w.End)
	if err != nil {
		return nil, fmt.Errorf("overview: %w", err)
	}
	var out []Health
	index := map[string]int{}
	var h Health
	_, err = pgx.ForEachRow(rows, []any{&h.Scenario, &h.Tally.Passed, &h.Tally.Failed, &h.Tally.TimedOut, &h.Tally.Excluded, &h.P95}, func() error {
		index[h.Scenario] = len(out)
		out = append(out, h)
		h.P95 = nil
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("overview: %w", err)
	}
	rows, err = s.db.Query(ctx, scenarios+`
		SELECT ids.scenario_id::text, t.* FROM ids CROSS JOIN LATERAL (
			SELECT id::text, status, duration_ms, finished_at, reason FROM runs
			WHERE scenario_id = ids.scenario_id ORDER BY finished_at DESC LIMIT $2
		) t WHERE ids.scenario_id IS NOT NULL ORDER BY t.finished_at, t.id`, project, RecentRuns)
	if err != nil {
		return nil, fmt.Errorf("overview: %w", err)
	}
	var scenario string
	var r Run
	_, err = pgx.ForEachRow(rows, []any{&scenario, &r.ID, &r.Status, &r.DurationMS, &r.FinishedAt, &r.Reason}, func() error {
		if i, ok := index[scenario]; ok { // сценарий мог появиться между запросами
			out[i].Recent = append(out[i].Recent, r)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("overview: %w", err)
	}
	return out, nil
}

// ProjectOf возвращает проект сценария. Пусто, если запусков ещё не было.
func (s *Store) ProjectOf(ctx context.Context, scenario string) (string, error) {
	rows, err := s.db.Query(ctx, "SELECT project_id::text FROM runs WHERE scenario_id = $1 LIMIT 1", scenario)
	if err != nil {
		return "", fmt.Errorf("read project of scenario: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(found) == 0 {
		return "", err
	}
	return found[0], nil
}
