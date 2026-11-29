package sqlx

import (
	"context"
	"database/sql"
)

func FollowerReadTx(ctx context.Context, readPool *sql.DB) (*sql.Tx, error) {
	return readPool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}
