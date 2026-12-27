package scenario

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/valid"
)

type Scenario struct {
	ID        string
	ProjectID string
	Name      string
	Spec      Spec
	CreatedAt time.Time
}

type Expander interface {
	ExpandEnv(ctx context.Context, projectID string, env map[string]string) (map[string]string, error)
}

type Store struct {
	db      *pgxpool.Pool
	secrets Expander
}

func NewStore(db *pgxpool.Pool, secrets Expander) *Store { return &Store{db, secrets} }

const columns = "id::text, project_id::text, name, spec, created_at"

func (s *Store) Create(ctx context.Context, projectID, name string, spec Spec) (Scenario, error) {
	name, spec, err := clean(name, spec)
	if err != nil {
		return Scenario{}, err
	}
	return s.one(ctx, name, "INSERT INTO scenarios (id, project_id, name, spec) VALUES ($1, $2, $3, $4) RETURNING "+columns,
		id.New(), projectID, name, spec)
}

func (s *Store) Get(ctx context.Context, scenarioID string) (Scenario, error) {
	return s.one(ctx, scenarioID, "SELECT "+columns+" FROM scenarios WHERE id = $1", scenarioID)
}

func (s *Store) List(ctx context.Context, projectID string) ([]Scenario, error) {
	rows, err := s.db.Query(ctx, "SELECT "+columns+" FROM scenarios WHERE project_id = $1 ORDER BY name, id", projectID)
	if err != nil {
		return nil, fmt.Errorf("list scenarios: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Scenario])
}

func (s *Store) Update(ctx context.Context, scenarioID, name string, spec Spec) (Scenario, error) {
	name, spec, err := clean(name, spec)
	if err != nil {
		return Scenario{}, err
	}
	return s.one(ctx, name, "UPDATE scenarios SET name = $2, spec = $3 WHERE id = $1 RETURNING "+columns, scenarioID, name, spec)
}

// Delete удаляет сценарий. Его расписания выключит scheduler, когда не найдёт
// сценарий при выдаче.
func (s *Store) Delete(ctx context.Context, scenarioID string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM scenarios WHERE id = $1", scenarioID)
	if err != nil {
		return fmt.Errorf("delete scenario: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("scenario %s: %w", scenarioID, errs.NotFound)
	}
	return nil
}

func (s *Store) Resolve(ctx context.Context, scenarioID string) (Scenario, error) {
	sc, err := s.Get(ctx, scenarioID)
	if err != nil {
		return Scenario{}, err
	}
	if sc.Spec.Env, err = s.secrets.ExpandEnv(ctx, sc.ProjectID, sc.Spec.Env); err != nil {
		return Scenario{}, err
	}
	// Секрет мог вырасти после того, как сценарий сохранили.
	return sc, checkEnvSize(sc.Spec.Env)
}

func (s *Store) one(ctx context.Context, what, sql string, args ...any) (Scenario, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return Scenario{}, fmt.Errorf("scenario: %w", err)
	}
	sc, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Scenario])
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Scenario{}, fmt.Errorf("scenario %s: %w", what, errs.NotFound)
	case pg.IsUnique(err, "scenarios_name"):
		return Scenario{}, fmt.Errorf("scenario %q already exists in this project: %w", what, errs.Conflict)
	case pg.IsForeignKey(err, "scenarios_project"):
		return Scenario{}, fmt.Errorf("project: %w", errs.NotFound)
	case err != nil:
		return Scenario{}, fmt.Errorf("scenario: %w", err)
	}
	return sc, nil
}

func clean(name string, spec Spec) (string, Spec, error) {
	name, err := valid.Name(name)
	if err != nil {
		return "", Spec{}, err
	}
	spec, err = spec.Normalize()
	return name, spec, err
}
