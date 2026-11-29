package sqlx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
)

type Tx struct {
	*sql.Tx
	mu          sync.Mutex
	afterCommit []func()
}

func BeginTx(ctx context.Context, db txBeginner) (*Tx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx}, nil
}

func (t *Tx) AfterCommit(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.afterCommit = append(t.afterCommit, fn)
}

func (t *Tx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	t.mu.Lock()
	pending := t.afterCommit
	t.afterCommit = nil
	t.mu.Unlock()
	for _, fn := range pending {
		fn()
	}
	return nil
}

var ErrUntrackedTransaction = errors.New("after-commit work needs a transaction begun with sqlx.BeginTx or a plain database handle")

type QueryableWrapper interface {
	Unwrap() Queryable
}

func baseQueryable(q Queryable) Queryable {
	for {
		w, ok := q.(QueryableWrapper)
		if !ok {
			return q
		}
		q = w.Unwrap()
	}
}

func canRunAfterCommit(q Queryable) error {
	switch base := baseQueryable(q).(type) {
	case *Tx, *sql.DB:
		return nil
	default:
		return fmt.Errorf("%w (got %T)", ErrUntrackedTransaction, base)
	}
}

func afterCommit(q Queryable, fn func()) error {
	switch base := baseQueryable(q).(type) {
	case *Tx:
		base.AfterCommit(fn)
		return nil
	case *sql.DB:
		fn()
		return nil
	default:
		return fmt.Errorf("%w (got %T)", ErrUntrackedTransaction, base)
	}
}

// txBeginner is satisfied by *sql.DB. A Queryable that is already a *sql.Tx
// does not implement it, so nested calls reuse the caller's transaction.
type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// InTx runs fn inside a transaction on q. When q is already a transaction (the
// store was built by Store.Tx), fn runs on it directly and the caller owns
// commit and rollback. A RebindingQueryable is unwrapped to begin the
// transaction and re-wrapped around it so placeholders keep being rewritten.
func InTx(ctx context.Context, q Queryable, fn func(Queryable) error) error {
	inner := q
	rebind := false
	if r, ok := q.(RebindingQueryable); ok {
		inner = r.Q
		rebind = true
	}
	b, ok := inner.(txBeginner)
	if !ok {
		return fn(q)
	}
	tx, err := BeginTx(ctx, b)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	var txq Queryable = tx
	if rebind {
		txq = RebindingQueryable{Q: tx}
	}
	if err := fn(txq); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
