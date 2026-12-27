package key

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/valid"
)

const idLength = 8

// Key это выданный ключ без самого секрета.
type Key struct {
	ID         string
	Name       string
	Grant      Grant
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
}

func (k Key) Prefix() string { return auth.KeyPrefix + k.ID }

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db} }

// Create выпускает ключ от имени creator и возвращает его секрет. Второй раз
// секрет не узнать: в базе лежит только хеш.
func (s *Store) Create(ctx context.Context, creator auth.Principal, name string, g Grant, expires *time.Time) (Key, string, error) {
	name, err := valid.Name(name)
	if err != nil {
		return Key{}, "", err
	}
	if len(g.Scopes) == 0 {
		return Key{}, "", fmt.Errorf("choose at least one permission: %w", errs.Invalid)
	}
	for i, p := range g.Projects {
		project, err := id.Parse("project", p)
		if err != nil {
			return Key{}, "", err
		}
		g.Projects[i] = project
	}
	for _, p := range g.Pools {
		if err := valid.Pool(p); err != nil {
			return Key{}, "", err
		}
	}
	if expires != nil {
		// Точность как у базы, иначе срок «такой же, как у создателя» выйдет позже.
		expires = new(expires.Truncate(time.Microsecond))
		if !expires.After(time.Now()) {
			return Key{}, "", fmt.Errorf("the key would already be expired: %w", errs.Invalid)
		}
	}
	var parent *string
	var parentExpires *time.Time
	if creator.Kind == auth.Key {
		parent = &creator.ID
		if err := s.db.QueryRow(ctx, "SELECT expires_at FROM api_keys WHERE id = $1", creator.ID).Scan(&parentExpires); err != nil {
			return Key{}, "", fmt.Errorf("read creator key: %w", err)
		}
	}
	if err := checkDelegation(creator, parentExpires, g, expires); err != nil {
		return Key{}, "", err
	}
	if err := s.projectsExist(ctx, g.Projects); err != nil {
		return Key{}, "", err
	}

	k := Key{ID: strings.ToLower(rand.Text()[:idLength]), Name: name, Grant: g, ExpiresAt: expires}
	secret := k.Prefix() + "_" + rand.Text()
	hash := sha256.Sum256([]byte(secret))
	err = s.db.QueryRow(ctx, `
		INSERT INTO api_keys (id, parent_id, name, hash, scopes, project_ids, pools, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING created_at`,
		k.ID, parent, k.Name, hash[:], g.Scopes, orEmpty(g.Projects), orEmpty(g.Pools), expires).Scan(&k.CreatedAt)
	if err != nil {
		return Key{}, "", fmt.Errorf("save key: %w", err)
	}
	return k, secret, nil
}

func (s *Store) projectsExist(ctx context.Context, projects []string) error {
	var missing *string
	err := s.db.QueryRow(ctx, `
		SELECT min(p::text) FROM unnest($1::uuid[]) AS p
		WHERE NOT EXISTS (SELECT FROM projects WHERE id = p)`, orEmpty(projects)).Scan(&missing)
	if err != nil {
		return fmt.Errorf("check projects: %w", err)
	}
	if missing != nil {
		return fmt.Errorf("project %s: %w", *missing, errs.NotFound)
	}
	return nil
}

const columns = `id, name, scopes, project_ids::text[] AS projects, pools, created_at, expires_at, last_used_at`

type row struct {
	ID         string
	Name       string
	Scopes     []auth.Scope
	Projects   []string
	Pools      []string
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
}

func (r row) key() Key {
	return Key{
		ID: r.ID, Name: r.Name, Grant: Grant{r.Scopes, r.Projects, r.Pools},
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt,
	}
}

// List возвращает действующие ключи, новые сверху. Ключ с ограничением по
// проектам видит только те, чьи проекты ему все доступны.
func (s *Store) List(ctx context.Context, viewer auth.Principal) ([]Key, error) {
	rows, err := s.db.Query(ctx, `SELECT `+columns+` FROM api_keys
		WHERE revoked_at IS NULL AND (cardinality($1::uuid[]) = 0 OR (project_ids <@ $1 AND cardinality(project_ids) > 0))
		ORDER BY created_at DESC, id`, orEmpty(viewer.Projects))
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[row])
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	keys := make([]Key, len(found))
	for i, r := range found {
		keys[i] = r.key()
	}
	return keys, nil
}

// Revoke отзывает ключ и всех, кого создали с его помощью: иначе отозванный
// ключ продолжал бы жить через потомка.
func (s *Store) Revoke(ctx context.Context, viewer auth.Principal, keyID string) error {
	tag, err := s.db.Exec(ctx, `
		WITH RECURSIVE family AS (
			SELECT id FROM api_keys
			WHERE id = $1 AND revoked_at IS NULL
			  AND (cardinality($2::uuid[]) = 0 OR (project_ids <@ $2 AND cardinality(project_ids) > 0))
			UNION
			SELECT k.id FROM api_keys k JOIN family f ON k.parent_id = f.id
		)
		UPDATE api_keys SET revoked_at = now() WHERE id IN (SELECT id FROM family) AND revoked_at IS NULL`,
		keyID, orEmpty(viewer.Projects))
	if err != nil {
		return fmt.Errorf("revoke key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("key %q: %w", keyID, errs.NotFound)
	}
	return nil
}

func (s *Store) Verify(ctx context.Context, secret string) (Key, error) {
	denied := fmt.Errorf("api key is not valid: %w", errs.Unauthenticated)
	keyID, _, ok := strings.Cut(strings.TrimPrefix(secret, auth.KeyPrefix), "_")
	if !ok || !strings.HasPrefix(secret, auth.KeyPrefix) || len(keyID) != idLength {
		return Key{}, denied
	}
	rows, err := s.db.Query(ctx, `SELECT `+columns+`, hash FROM api_keys
		WHERE id = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, keyID)
	if err != nil {
		return Key{}, fmt.Errorf("read key: %w", err)
	}
	found, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[struct {
		row
		Hash []byte
	}])
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, denied
	}
	if err != nil {
		return Key{}, fmt.Errorf("read key: %w", err)
	}
	if hash := sha256.Sum256([]byte(secret)); subtle.ConstantTimeCompare(hash[:], found.Hash) != 1 {
		return Key{}, denied
	}
	if _, err := s.db.Exec(ctx, `UPDATE api_keys SET last_used_at = now()
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, keyID); err != nil {
		return Key{}, fmt.Errorf("touch key: %w", err)
	}
	return found.key(), nil
}

func (s *Store) VerifyKey(ctx context.Context, secret string) (auth.Principal, error) {
	k, err := s.Verify(ctx, secret)
	if err != nil {
		return auth.Principal{}, err
	}
	return auth.Principal{
		Kind: auth.Key, ID: k.ID, Name: k.Name,
		Scopes: k.Grant.Scopes, Projects: k.Grant.Projects, Pools: k.Grant.Pools,
	}, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
