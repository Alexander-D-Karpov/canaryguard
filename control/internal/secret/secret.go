// Package secret хранит секреты проектов и подставляет их в переменные
// окружения сценария.
package secret

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/seal"
)

const maxValue = 32 << 10

var secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// Secret это имя секрета. Значение наружу не отдаём.
type Secret struct {
	Name      string
	UpdatedAt time.Time
}

type Store struct {
	db  *pgxpool.Pool
	box *seal.Key
}

func NewStore(db *pgxpool.Pool, box *seal.Key) *Store { return &Store{db, box} }

// place привязывает шифротекст к месту: переставленный в базе в другой проект
// или под другое имя, он не расшифруется.
func place(projectID, name string) string { return "secret/" + projectID + "/" + name }

func (s *Store) Put(ctx context.Context, projectID, name, value string) (Secret, error) {
	if !secretName.MatchString(name) {
		return Secret{}, fmt.Errorf("name %q must be 1 to 64 characters A-Z, 0-9 and underscore, starting with a letter: %w", name, errs.Invalid)
	}
	if value == "" || len(value) > maxValue {
		return Secret{}, fmt.Errorf("value is %d bytes, want 1 to %d: %w", len(value), maxValue, errs.Invalid)
	}
	out := Secret{Name: name}
	err := s.db.QueryRow(ctx, `
		INSERT INTO secrets (project_id, name, sealed) VALUES ($1, $2, $3)
		ON CONFLICT (project_id, name) DO UPDATE SET sealed = excluded.sealed, updated_at = now()
		RETURNING updated_at`,
		projectID, name, s.box.Seal([]byte(value), place(projectID, name))).Scan(&out.UpdatedAt)
	if pg.IsForeignKey(err, "secrets_project") {
		return Secret{}, fmt.Errorf("project %s: %w", projectID, errs.NotFound)
	}
	if err != nil {
		return Secret{}, fmt.Errorf("save secret: %w", err)
	}
	return out, nil
}

func (s *Store) List(ctx context.Context, projectID string) ([]Secret, error) {
	rows, err := s.db.Query(ctx, "SELECT name, updated_at FROM secrets WHERE project_id = $1 ORDER BY name", projectID)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Secret])
}

func (s *Store) Delete(ctx context.Context, projectID, name string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM secrets WHERE project_id = $1 AND name = $2", projectID, name)
	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("secret %q: %w", name, errs.NotFound)
	}
	return nil
}

// ExpandEnv заменяет ссылки ${secret:NAME} значениями секретов проекта.
func (s *Store) ExpandEnv(ctx context.Context, projectID string, env map[string]string) (map[string]string, error) {
	values := map[string]string{}
	lookup := func(name string) (string, error) {
		if v, ok := values[name]; ok {
			return v, nil
		}
		v, err := s.value(ctx, projectID, name)
		if err != nil {
			return "", err
		}
		values[name] = v
		return v, nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		expanded, err := Expand(v, lookup)
		if err != nil {
			return nil, fmt.Errorf("variable %s: %w", k, err)
		}
		out[k] = expanded
	}
	return out, nil
}

func (s *Store) value(ctx context.Context, projectID, name string) (string, error) {
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT sealed FROM secrets WHERE project_id = $1 AND name = $2", projectID, name).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("secret %s is not set: %w", name, errs.Invalid)
	}
	if err != nil {
		return "", fmt.Errorf("read secret %s: %w", name, err)
	}
	value, err := s.box.Open(sealed, place(projectID, name))
	if err != nil {
		return "", fmt.Errorf("open secret %s: %w", name, err)
	}
	return string(value), nil
}

const refStart = "${secret:"

// Expand заменяет в строке каждую ссылку ${secret:NAME} тем, что вернёт lookup.
// Удвоенный доллар отменяет подстановку: $${secret:NAME} даёт ${secret:NAME}.
func Expand(s string, lookup func(name string) (string, error)) (string, error) {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(s, refStart)
		if !found {
			out.WriteString(s)
			return out.String(), nil
		}
		if literal, ok := strings.CutSuffix(before, "$"); ok {
			out.WriteString(literal + refStart)
			s = after
			continue
		}
		name, rest, closed := strings.Cut(after, "}")
		if !closed || !secretName.MatchString(name) {
			return "", fmt.Errorf("%q is not a secret reference, want ${secret:NAME}: %w", refStart+firstLine(after), errs.Invalid)
		}
		value, err := lookup(name)
		if err != nil {
			return "", err
		}
		out.WriteString(before + value)
		s = rest
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return s
}
