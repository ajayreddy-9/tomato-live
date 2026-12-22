package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	missing  = errors.New("missing order")
	conflict = errors.New("payment conflict")
	mismatch = errors.New("amount mismatch")
)

func record(ctx context.Context, pool *pgxpool.Pool, e event) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var total int64
		var paid bool
		err := tx.QueryRow(ctx, `SELECT total,payment_status='SUCCEEDED' FROM orders WHERE id=$1 FOR UPDATE`, e.Data.OrderID).Scan(&total, &paid)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || total != e.Data.Amount || paid {
			var same bool
			check := tx.QueryRow(ctx, `SELECT order_id=$2 AND amount=$3 FROM webhook_events WHERE event_id=$1`, e.ID, e.Data.OrderID, e.Data.Amount).Scan(&same)
			if check == nil {
				if same {
					return nil
				}
				return conflict
			}
			if !errors.Is(check, pgx.ErrNoRows) {
				return check
			}
			if err != nil {
				return missing
			}
			if paid {
				return conflict
			}
			return mismatch
		}
		tag, err := tx.Exec(ctx, `INSERT INTO webhook_events(event_id,order_id,amount) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, e.ID, e.Data.OrderID, e.Data.Amount)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return conflict
		}
		// Late success preserves CANCELLED and activates the generated refund flag.
		_, err = tx.Exec(ctx, `UPDATE orders SET payment_status='SUCCEEDED' WHERE id=$1`, e.Data.OrderID)
		return err
	})
}
