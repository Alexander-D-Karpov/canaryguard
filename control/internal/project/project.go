package project

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/valid"
)

type Project struct {
	ID          string
	Name        string
	Description string
	CreatedAt   time.Time
}

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db} }

const columns = "id::text, name, description, created_at"

func (s *Store) Create(ctx context.Context, name, description string) (Project, error) {
	name, description, err := clean(name, description)
	if err != nil {
		return Project{}, err
	}
	return s.one(ctx, name, "INSERT INTO projects (id, name, description) VALUES ($1, $2, $3) RETURNING "+columns, id.New(), name, description)
}

func (s *Store) Get(ctx context.Context, projectID string) (Project, error) {
	return s.one(ctx, projectID, "SELECT "+columns+" FROM projects WHERE id = $1", projectID)
}

// List возвращает проекты по имени. only ограничивает список, пустой значит все.
func (s *Store) List(ctx context.Context, only []string) ([]Project, error) {
	if only == nil {
		only = []string{}
	}
	rows, err := s.db.Query(ctx, "SELECT "+columns+` FROM projects
		WHERE cardinality($1::uuid[]) = 0 OR id = ANY($1) ORDER BY name, id`, only)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Project])
}

func (s *Store) Update(ctx context.Context, projectID, name, description string) (Project, error) {
	name, description, err := clean(name, description)
	if err != nil {
		return Project{}, err
	}
	return s.one(ctx, name, "UPDATE projects SET name = $2, description = $3 WHERE id = $1 RETURNING "+columns, projectID, name, description)
}

// Delete удаляет проект вместе со сценариями и секретами.
func (s *Store) Delete(ctx context.Context, projectID string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM projects WHERE id = $1", projectID)
	if err != nil {
		return fmt.Errorf("delete project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("project %s: %w", projectID, errs.NotFound)
	}
	return nil
}

func (s *Store) one(ctx context.Context, what, sql string, args ...any) (Project, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return Project{}, fmt.Errorf("project: %w", err)
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Project])
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Project{}, fmt.Errorf("project %s: %w", what, errs.NotFound)
	case pg.IsUnique(err, "projects_name"):
		return Project{}, fmt.Errorf("project %q already exists: %w", what, errs.Conflict)
	case err != nil:
		return Project{}, fmt.Errorf("project: %w", err)
	}
	return p, nil
}

func clean(name, description string) (string, string, error) {
	name, err := valid.Name(name)
	if err != nil {
		return "", "", err
	}
	description = strings.TrimSpace(description)
	if utf8.RuneCountInString(description) > 1000 {
		return "", "", fmt.Errorf("description must be at most 1000 characters: %w", errs.Invalid)
	}
	return name, description, nil
}
