package payment

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository berisi semua query SQL. Tidak ada aturan bisnis di sini.
// Error database diterjemahkan ke error domain.
type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// OutletByToken mencari outlet pemilik test token.
func (r *Repository) OutletByToken(ctx context.Context, token string) (Outlet, error) {
	const sql = `SELECT id, name FROM outlets WHERE api_token = $1`

	var o Outlet
	err := r.pool.QueryRow(ctx, sql, token).Scan(&o.ID, &o.Name)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Outlet{}, ErrUnauthorized
		}
		return Outlet{}, err
	}
	return o, nil
}

// BillByID mengambil data tagihan.
func (r *Repository) BillByID(ctx context.Context, billID string) (Bill, error) {
	const sql = `SELECT id, outlet_id, amount FROM bills WHERE id = $1`

	var b Bill
	err := r.pool.QueryRow(ctx, sql, billID).Scan(&b.ID, &b.OutletID, &b.Amount)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Bill{}, ErrBillNotFound
		}
		return Bill{}, err
	}
	return b, nil
}

// InsertPending menyimpan transaksi baru berstatus PENDING.
//
//	created = true  -> request ini pemenang dan boleh memanggil principal
//	created = false -> salah satu unique constraint tertabrak:
//	                   (outlet, Idempotency-Key) ATAU tagihan sudah punya transaksi aktif
//
// Memakai pool langsung (autocommit), sehingga baris PENDING sudah ter-commit
// sebelum principal dipanggil.
func (r *Repository) InsertPending(ctx context.Context, trx Transaction) (created bool, err error) {
	const sql = `
		INSERT INTO transactions (id, outlet_id, bill_id, amount, idempotency_key, request_hash)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT DO NOTHING
		RETURNING id`

	var insertedID string
	err = r.pool.QueryRow(ctx, sql,
		trx.ID, trx.OutletID, trx.BillID, trx.Amount, trx.IdempotencyKey, trx.RequestHash,
	).Scan(&insertedID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil // bentrok constraint = hasil normal, bukan error
		}
		return false, err
	}
	return true, nil
}

const transactionColumns = `id, outlet_id, bill_id, amount, idempotency_key, request_hash, status, created_at, updated_at`

// scanTransaction membaca satu baris transaksi. Urutan Scan = urutan transactionColumns.
func scanTransaction(row pgx.Row) (Transaction, error) {
	var t Transaction
	err := row.Scan(
		&t.ID,
		&t.OutletID,
		&t.BillID,
		&t.Amount,
		&t.IdempotencyKey,
		&t.RequestHash,
		&t.Status,
		&t.CreatedAt,
		&t.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Transaction{}, ErrTransactionNotFound
		}
		return Transaction{}, err
	}
	return t, nil
}

// TransactionByKey mencari transaksi berdasarkan (outlet, Idempotency-Key).
func (r *Repository) TransactionByKey(ctx context.Context, outletID, idempotencyKey string) (Transaction, error) {
	const sql = `SELECT ` + transactionColumns + `
		FROM transactions
		WHERE outlet_id = $1 AND idempotency_key = $2`

	return scanTransaction(r.pool.QueryRow(ctx, sql, outletID, idempotencyKey))
}

// TransactionByID mencari transaksi berdasarkan id (= reference ke principal).
func (r *Repository) TransactionByID(ctx context.Context, id string) (Transaction, error) {
	const sql = `SELECT ` + transactionColumns + `
		FROM transactions
		WHERE id = $1`

	return scanTransaction(r.pool.QueryRow(ctx, sql, id))
}
