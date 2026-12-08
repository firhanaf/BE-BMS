-- Skema Adapter Principal (PostgreSQL)
-- Semua nominal dalam rupiah, disimpan sebagai BIGINT (bukan float).

CREATE TABLE outlets (
    id          TEXT PRIMARY KEY,               -- contoh: 'OUTLET-001'
    name        TEXT NOT NULL,
    api_token   TEXT NOT NULL UNIQUE            -- test token; di production simpan hash-nya
);

CREATE TABLE bills (
    id          TEXT PRIMARY KEY,               -- contoh: 'BILL-001'
    outlet_id   TEXT NOT NULL REFERENCES outlets(id),
    amount      BIGINT NOT NULL CHECK (amount > 0)
);

CREATE TABLE transactions (
    id               TEXT PRIMARY KEY,          -- reference ke principal, contoh: 'TRX-...'
    outlet_id        TEXT NOT NULL REFERENCES outlets(id),
    bill_id          TEXT NOT NULL REFERENCES bills(id),
    amount           BIGINT NOT NULL CHECK (amount > 0),
    idempotency_key  TEXT NOT NULL,
    request_hash     TEXT NOT NULL,             -- sha256 dari billId + amount (bukan raw body)
    status           TEXT NOT NULL DEFAULT 'PENDING'
                     CHECK (status IN ('PENDING', 'SUCCESS', 'FAILED')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- Aturan 1: Idempotency-Key berlaku per outlet.
    CONSTRAINT uq_transactions_outlet_key UNIQUE (outlet_id, idempotency_key)
);

-- Aturan 2: satu tagihan hanya boleh punya satu transaksi yang "hidup" atau berhasil.
-- Transaksi FAILED tidak ikut dihitung, jadi tagihan boleh dibayar ulang dengan key baru.
CREATE UNIQUE INDEX uq_transactions_active_bill
    ON transactions (bill_id)
    WHERE status IN ('PENDING', 'SUCCESS');

-- Satu baris = satu transisi status yang benar-benar terjadi (hanya ditulis oleh pemenang).
CREATE TABLE transaction_status_history (
    id              BIGSERIAL PRIMARY KEY,
    transaction_id  TEXT NOT NULL REFERENCES transactions(id),
    from_status     TEXT NOT NULL,
    to_status       TEXT NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('PRINCIPAL_RESPONSE', 'CALLBACK')),
    event_id        TEXT,                       -- terisi jika sumbernya callback
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_history_transaction ON transaction_status_history (transaction_id);

-- Hasil final yang bertentangan dengan status final yang sudah tersimpan, untuk ditinjau manusia.
CREATE TABLE status_conflicts (
    id               BIGSERIAL PRIMARY KEY,
    transaction_id   TEXT NOT NULL REFERENCES transactions(id),
    current_status   TEXT NOT NULL,
    incoming_status  TEXT NOT NULL,
    source           TEXT NOT NULL,
    event_id         TEXT,
    raw_payload      JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
