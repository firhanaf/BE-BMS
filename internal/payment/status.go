package payment

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ApplyFinalStatus adalah SATU-SATUNYA jalan untuk mengubah status transaksi.
// Dipakai oleh response langsung principal, response retry, dan callback.
//
//   - Hasil non-final (PENDING) diabaikan, sehingga response PENDING yang terlambat
//     tidak pernah menimpa status final (skenario 5).
//   - UPDATE bersyarat WHERE status = 'PENDING' menjamin hanya satu pemenang
//     walaupun beberapa hasil datang bersamaan (skenario 4).
//   - Status, history, dan catatan konflik ditulis dalam satu database transaction.
func (r *Repository) ApplyFinalStatus(
	ctx context.Context,
	transactionID string,
	newStatus Status,
	source Source,
	eventID string, // kosong kalau sumbernya bukan callback
	rawPayload []byte, // disimpan ke status_conflicts kalau terjadi konflik (boleh nil)
) (Outcome, error) {
	if !newStatus.IsFinal() {
		return OutcomeIgnored, nil
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	// Rollback setelah Commit tidak melakukan apa-apa, jadi aman di-defer.
	defer func() { _ = tx.Rollback(ctx) }()

	// Langkah 1: coba menjadi pemenang. Baris dikunci selama UPDATE; request lain yang
	// datang bersamaan menunggu, lalu melihat status sudah bukan PENDING (rows = 0).
	tag, err := tx.Exec(ctx, `
		UPDATE transactions
		SET status = $2, updated_at = now()
		WHERE id = $1 AND status = 'PENDING'`,
		transactionID, string(newStatus),
	)
	if err != nil {
		return "", err
	}

	if tag.RowsAffected() == 1 {
		// Pemenang: tulis history di transaction yang sama.
		_, err = tx.Exec(ctx, `
			INSERT INTO transaction_status_history (transaction_id, from_status, to_status, source, event_id)
			VALUES ($1, 'PENDING', $2, $3, NULLIF($4, ''))`,
			transactionID, string(newStatus), string(source), eventID,
		)
		if err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return OutcomeApplied, nil
	}

	// Langkah 2: bukan pemenang. Baca status yang sudah tersimpan.
	var current string
	err = tx.QueryRow(ctx, `SELECT status FROM transactions WHERE id = $1`, transactionID).Scan(&current)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrTransactionNotFound
		}
		return "", err
	}

	if Status(current) == newStatus {
		// Duplikat: hasil yang sama sudah tersimpan. Tidak ada perubahan.
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return OutcomeDuplicate, nil
	}

	// Konflik: status final berbeda sudah tersimpan. Status TIDAK diubah, hanya dicatat.
	var payload any // NULL kalau tidak ada raw payload
	if rawPayload != nil {
		payload = rawPayload
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO status_conflicts (transaction_id, current_status, incoming_status, source, event_id, raw_payload)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6)`,
		transactionID, current, string(newStatus), string(source), eventID, payload,
	)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return OutcomeConflict, nil
}
