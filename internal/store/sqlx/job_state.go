package sqlx

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type JobStateStore struct {
	q Queryable
	d Dialect
}

func NewJobStateStore(q Queryable, d Dialect) *JobStateStore {
	return &JobStateStore{q: q, d: d}
}

func (s *JobStateStore) Get(ctx context.Context, name string) (string, error) {
	var value string
	err := s.q.QueryRowContext(ctx, `SELECT value FROM job_state WHERE name = ?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	return value, err
}

func (s *JobStateStore) Set(ctx context.Context, name, value string) error {
	_, err := s.q.ExecContext(ctx,
		`INSERT INTO job_state (name, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT (name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		name, value, s.d.TimeArg(time.Now().UTC()))
	return err
}

var likePrefixEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (s *JobStateStore) ListPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.q.QueryContext(ctx, `SELECT name, value FROM job_state WHERE name LIKE ? ESCAPE '\'`, likePrefixEscaper.Replace(prefix)+"%")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, rows.Err()
}

func (s *JobStateStore) Delete(ctx context.Context, name string) error {
	_, err := s.q.ExecContext(ctx, `DELETE FROM job_state WHERE name = ?`, name)
	return err
}
