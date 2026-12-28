package channel

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/seal"
	"go.akarpov.ru/canaryguard/common/valid"
)

const MaxThreshold = 20

type Channel struct {
	ID        string
	ProjectID string
	Name      string
	Target    Target
	Threshold int32
	Enabled   bool
}

type Store struct {
	db  *pgxpool.Pool
	box *seal.Key
}

func NewStore(db *pgxpool.Pool, box *seal.Key) *Store { return &Store{db, box} }

func place(id string) string { return "channel/" + id }

func (c *Channel) check() error {
	var err error
	if c.Name, err = valid.Name(c.Name); err != nil {
		return err
	}
	if c.Threshold == 0 {
		c.Threshold = 1
	}
	if c.Threshold < 1 || c.Threshold > MaxThreshold {
		return fmt.Errorf("failure_threshold is %d, want 1 to %d: %w", c.Threshold, MaxThreshold, errs.Invalid)
	}
	return c.Target.check()
}

func (c Channel) taken(err error) error {
	if pg.IsUnique(err, "channels_name") {
		return fmt.Errorf("channel %q already exists in this project: %w", c.Name, errs.Conflict)
	}
	return fmt.Errorf("save channel: %w", err)
}

func (s *Store) Create(ctx context.Context, c Channel) (Channel, error) {
	if err := c.check(); err != nil {
		return Channel{}, err
	}
	c.ID, c.Enabled = id.New(), true
	_, err := s.db.Exec(ctx, `
		INSERT INTO channels (id, project_id, name, kind, address, sealed, failure_threshold) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		c.ID, c.ProjectID, c.Name, c.Target.Kind, c.Target.Address, s.box.Seal([]byte(c.Target.Secret), place(c.ID)), c.Threshold)
	if err != nil {
		return Channel{}, c.taken(err)
	}
	return c, nil
}

const columns = "id::text, project_id::text, name, kind, address, sealed, failure_threshold, enabled"

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *Store) read(ctx context.Context, db querier, where string, args ...any) ([]Channel, error) {
	rows, err := db.Query(ctx, "SELECT "+columns+" FROM channels "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read channels: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Channel, error) {
		var c Channel
		var sealed []byte
		if err := row.Scan(&c.ID, &c.ProjectID, &c.Name, &c.Target.Kind, &c.Target.Address, &sealed, &c.Threshold, &c.Enabled); err != nil {
			return Channel{}, err
		}
		secret, err := s.box.Open(sealed, place(c.ID))
		if err != nil {
			return Channel{}, fmt.Errorf("channel %s: %w", c.ID, err)
		}
		c.Target.Secret = string(secret)
		return c, nil
	})
}

func (s *Store) one(ctx context.Context, db querier, channelID, lock string) (Channel, error) {
	found, err := s.read(ctx, db, "WHERE id = $1"+lock, channelID)
	if err != nil {
		return Channel{}, err
	}
	if len(found) == 0 {
		return Channel{}, fmt.Errorf("channel %s: %w", channelID, errs.NotFound)
	}
	return found[0], nil
}

// Get возвращает канал вместе с секретом.
func (s *Store) Get(ctx context.Context, channelID string) (Channel, error) {
	return s.one(ctx, s.db, channelID, "")
}

func (s *Store) List(ctx context.Context, projectID string) ([]Channel, error) {
	return s.read(ctx, s.db, "WHERE project_id = $1 ORDER BY name", projectID)
}

// Update заменяет описание канала. Пустой секрет того же вида значит «оставить
// прежний».
func (s *Store) Update(ctx context.Context, next Channel) (Channel, error) {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		old, err := s.one(ctx, tx, next.ID, " FOR UPDATE")
		if err != nil {
			return err
		}
		next.ProjectID = old.ProjectID
		if next.Target.Kind == old.Target.Kind && next.Target.Secret == "" {
			next.Target.Secret = old.Target.Secret
		}
		if err := next.check(); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE channels SET name = $2, kind = $3, address = $4, sealed = $5, failure_threshold = $6, enabled = $7 WHERE id = $1`,
			next.ID, next.Name, next.Target.Kind, next.Target.Address, s.box.Seal([]byte(next.Target.Secret), place(next.ID)), next.Threshold, next.Enabled)
		if err != nil {
			return next.taken(err)
		}
		return nil
	})
	return next, err
}

// Delete удаляет канал вместе с журналом его отправок.
func (s *Store) Delete(ctx context.Context, channelID string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM channels WHERE id = $1", channelID)
	if err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("channel %s: %w", channelID, errs.NotFound)
	}
	return nil
}
