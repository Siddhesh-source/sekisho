package algorithm

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PostgresSchema creates the tables and functions that PostgreSQL needs. It
// can run again at any time.
//
//go:embed postgres.sql
var PostgresSchema string

// Querier is a connection to PostgreSQL, or a pool of them.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	sqlDecide = "SELECT seki.decide_1($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)"
	sqlReturn = "SELECT seki.return_1($1, $2, $3, $4, $5, $6, $7, $8, $9)"
)

// DecideSQL does the same as Scripts.Decide, in one statement and so in one
// transaction of its own.
func DecideSQL(ctx context.Context, q Querier, r Request) (Answer, error) {
	return r.decide(func(around []int64) (reply []int64, err error) {
		return reply, q.QueryRow(ctx, sqlDecide, r.sqlArgs(around, nil)...).Scan(&reply)
	})
}

// GiveBackSQL does the same as Scripts.GiveBack.
func GiveBackSQL(ctx context.Context, q Querier, r Request, a Answer) (bool, error) {
	if err := r.validateReturn(a); err != nil {
		return false, err
	}
	var n int64
	if err := q.QueryRow(ctx, sqlReturn, r.sqlReturnArgs(a, nil)...).Scan(&n); err != nil {
		return false, fmt.Errorf("give back: %w", err)
	}
	return n == 1, nil
}

// Queue adds a decision at a chosen time to a batch, for a replay.
func Queue(b *pgx.Batch, r Request, around []int64, now int64) *pgx.QueuedQuery {
	return b.Queue(sqlDecide, r.sqlArgs(around, &now)...)
}

// QueueBack adds the return of a decision at a chosen time to a batch.
func QueueBack(b *pgx.Batch, r Request, a Answer, now int64) *pgx.QueuedQuery {
	return b.Queue(sqlReturn, r.sqlReturnArgs(a, &now)...)
}

func (r Request) sqlArgs(around []int64, now *int64) []any {
	keys, kinds := make([]string, len(r.Counts)), make([]string, len(r.Counts))
	sizes := make([]int32, len(r.Counts))
	var numbers []int64
	for i, c := range r.Counts {
		own := c.Limit.numbers(around[i])
		keys[i], kinds[i], sizes[i] = c.Key+":"+c.Limit.Tag(), string(c.Limit.Kind), int32(len(own))
		numbers = append(numbers, own...)
	}
	return []any{r.Asks, r.Cost, r.Record, keys, kinds, numbers, sizes, !r.Known, r.keep().Microseconds(), now}
}

func (r Request) sqlReturnArgs(a Answer, now *int64) []any {
	ats := make([]int64, len(a.Limits))
	for i, l := range a.Limits {
		ats[i] = l.At
	}
	args := r.sqlArgs(ats, now)
	return append(args[:7:7], ats, now)
}
