package payment

import (
	"errors"
	"time"
)

// Status transaksi. Satu-satunya transisi yang sah: PENDING -> SUCCESS atau PENDING -> FAILED.
type Status string

const (
	StatusPending Status = "PENDING"
	StatusFailed  Status = "FAILED"
	StatusSuccess Status = "SUCCESS"
)

// IsFinal: SUCCESS dan FAILED adalah status final dan tidak boleh berubah lagi.
func (s Status) IsFinal() bool {
	return s == StatusSuccess || s == StatusFailed
}

// Source mencatat dari mana hasil final datang (kolom source di transaction_status_history).
type Source string

const (
	SourcePrincipalResponse Source = "PRINCIPAL_RESPONSE"
	SourceCallback          Source = "CALLBACK"
)

// Outcome adalah hasil dari ApplyFinalStatus.
type Outcome string

const (
	OutcomeApplied   Outcome = "APPLIED"   // pemenang: status berubah dan history ditulis
	OutcomeDuplicate Outcome = "DUPLICATE" // status final yang SAMA sudah tersimpan, tidak ada perubahan
	OutcomeConflict  Outcome = "CONFLICT"  // status final yang BERBEDA sudah tersimpan, konflik dicatat
	OutcomeIgnored   Outcome = "IGNORED"   // hasil bukan final (PENDING), diabaikan
)

type Outlet struct {
	ID   string
	Name string
}

type Bill struct {
	ID       string
	OutletID string
	Amount   int64
}

type Transaction struct {
	ID             string // juga dipakai sebagai reference ke principal
	OutletID       string
	BillID         string
	Amount         int64
	IdempotencyKey string
	RequestHash    string
	Status         Status
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// PaymentRequest adalah body POST /payments dari channel.
type PaymentRequest struct {
	BillID string `json:"billId"`
	Amount int64  `json:"amount"`
}

// PaymentResult adalah response ke channel.
type PaymentResult struct {
	TransactionID string `json:"transactionId"`
	Status        Status `json:"status"`
	Created       bool   `json:"-"` // true = transaksi baru (201), false = replay (200)
}

// CallbackPayload adalah body POST /callbacks/principal.
type CallbackPayload struct {
	EventID   string `json:"eventId"`
	Reference string `json:"reference"`
	Status    Status `json:"status"`
	Amount    int64  `json:"amount"`
}

// Error domain. Handler memetakan error ini ke kode HTTP (lihat writeError).
var (
	ErrUnauthorized             = errors.New("invalid token")
	ErrInvalidRequestBody       = errors.New("invalid request body")
	ErrMissingIdempotencyKey    = errors.New("idempotency-key header is required")
	ErrInvalidAmount            = errors.New("amount must be a positive integer")
	ErrBillNotFound             = errors.New("bill not found")
	ErrBillForbidden            = errors.New("bill does not belong to this outlet")
	ErrAmountMismatch           = errors.New("amount does not match bill")
	ErrIdempotencyConflict      = errors.New("idempotency-key reused with a different payload")
	ErrBillHasActiveTransaction = errors.New("bill already has an active transaction")
	ErrTransactionNotFound      = errors.New("transaction not found")
	ErrInvalidSignature         = errors.New("invalid signature")
	ErrInvalidCallbackPayload   = errors.New("invalid callback payload")
	ErrInvalidCallbackStatus    = errors.New("callback status must be SUCCESS or FAILED")
	ErrCallbackAmountMismatch   = errors.New("callback amount does not match transaction")
)
