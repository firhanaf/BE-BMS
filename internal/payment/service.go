package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/signature"
)

// Service berisi alur bisnis. Handler hanya mengurus HTTP, repository hanya SQL.
type Service struct {
	repo           *Repository
	principal      PrincipalClient
	callbackSecret []byte
}

func NewService(repo *Repository, principal PrincipalClient, callbackSecret []byte) *Service {
	return &Service{
		repo:           repo,
		principal:      principal,
		callbackSecret: callbackSecret,
	}
}

// requestHash dihitung dari field yang sudah di-parse, bukan raw body.
// Pemisah "|" mencegah tabrakan seperti "BILL-1"+"160000" vs "BILL-11"+"60000".
func requestHash(req PaymentRequest) string {
	payload := fmt.Sprintf("%s|%d", req.BillID, req.Amount)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// newTransactionID membuat reference unik yang tidak bisa ditebak (crypto/rand).
func newTransactionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate transaction id: %w", err)
	}
	return "TRX-" + hex.EncodeToString(b), nil
}

// CreatePayment menjalankan alur POST /payments (catatan desain: "Alur POST /payments").
func (s *Service) CreatePayment(ctx context.Context, token, idempotencyKey string, req PaymentRequest) (PaymentResult, error) {
	// 1. Autentikasi.
	outlet, err := s.repo.OutletByToken(ctx, token)
	if err != nil {
		return PaymentResult{}, err
	}

	// 2. Validasi dasar.
	if idempotencyKey == "" {
		return PaymentResult{}, ErrMissingIdempotencyKey
	}
	if req.Amount <= 0 {
		return PaymentResult{}, ErrInvalidAmount
	}

	// 3. Key yang sudah pernah dipakai dicek SEBELUM validasi tagihan (skenario 1):
	//    key sama + payload beda harus 409, bukan 422.
	hash := requestHash(req)

	existing, err := s.repo.TransactionByKey(ctx, outlet.ID, idempotencyKey)
	switch {
	case err == nil:
		return replay(existing, hash)
	case !errors.Is(err, ErrTransactionNotFound):
		return PaymentResult{}, err
	}

	// 4. Validasi tagihan. Semua selesai SEBELUM menyimpan atau memanggil principal (skenario 7).
	bill, err := s.repo.BillByID(ctx, req.BillID)
	if err != nil {
		return PaymentResult{}, err
	}
	if bill.OutletID != outlet.ID {
		return PaymentResult{}, ErrBillForbidden
	}
	if req.Amount != bill.Amount {
		return PaymentResult{}, ErrAmountMismatch
	}

	// 5. Simpan PENDING (commit dulu), baru panggil principal.
	trxID, err := newTransactionID()
	if err != nil {
		return PaymentResult{}, err
	}
	trx := Transaction{
		ID:             trxID,
		OutletID:       outlet.ID,
		BillID:         bill.ID,
		Amount:         req.Amount,
		IdempotencyKey: idempotencyKey,
		RequestHash:    hash,
		Status:         StatusPending,
	}

	created, err := s.repo.InsertPending(ctx, trx)
	if err != nil {
		return PaymentResult{}, err
	}

	if !created {
		// Kalah saat INSERT: request lain yang datang bersamaan menang lebih dulu.
		existing, err = s.repo.TransactionByKey(ctx, outlet.ID, idempotencyKey)
		if err != nil {
			if errors.Is(err, ErrTransactionNotFound) {
				// Key ini belum ada, berarti yang tertabrak aturan satu tagihan (skenario 2).
				return PaymentResult{}, ErrBillHasActiveTransaction
			}
			return PaymentResult{}, err
		}
		return replay(existing, hash)
	}

	// 6. Hanya pemenang yang memanggil principal.
	s.callPrincipal(ctx, trx)

	status, err := s.currentStatus(ctx, trx.ID)
	if err != nil {
		return PaymentResult{}, err
	}
	return PaymentResult{TransactionID: trx.ID, Status: status, Created: true}, nil
}

// replay mengembalikan transaksi yang sudah ada kalau payload-nya sama,
// atau 409 kalau key yang sama dipakai untuk payload berbeda.
func replay(existing Transaction, hash string) (PaymentResult, error) {
	if existing.RequestHash != hash {
		return PaymentResult{}, ErrIdempotencyConflict
	}
	return PaymentResult{TransactionID: existing.ID, Status: existing.Status, Created: false}, nil
}

// callPrincipal mengirim pembayaran ke principal dengan reference = transactionId,
// lalu meneruskan hasil final ke ApplyFinalStatus.
// Timeout atau error jaringan TIDAK mengubah status: transaksi tetap PENDING.
func (s *Service) callPrincipal(ctx context.Context, trx Transaction) {
	resp, err := s.principal.Pay(ctx, PrincipalRequest{
		Reference: trx.ID,
		BillID:    trx.BillID,
		Amount:    trx.Amount,
	})
	if err != nil {
		log.Printf("principal call for %s failed, status stays PENDING: %v", trx.ID, err)
		return
	}

	outcome, err := s.repo.ApplyFinalStatus(ctx, trx.ID, resp.Status, SourcePrincipalResponse, "", nil)
	if err != nil {
		log.Printf("apply principal result for %s failed: %v", trx.ID, err)
		return
	}
	if outcome == OutcomeConflict {
		log.Printf("conflicting principal response for %s recorded for review", trx.ID)
	}
}

func (s *Service) currentStatus(ctx context.Context, transactionID string) (Status, error) {
	trx, err := s.repo.TransactionByID(ctx, transactionID)
	if err != nil {
		return "", err
	}
	return trx.Status, nil
}

// Retry mengirim ulang transaksi PENDING ke principal dengan reference yang sama.
// Di production jalur ini dipanggil scheduler rekonsiliasi; di sini lewat endpoint retry.
func (s *Service) Retry(ctx context.Context, token, transactionID string) (PaymentResult, error) {
	outlet, err := s.repo.OutletByToken(ctx, token)
	if err != nil {
		return PaymentResult{}, err
	}

	trx, err := s.repo.TransactionByID(ctx, transactionID)
	if err != nil {
		return PaymentResult{}, err
	}
	if trx.OutletID != outlet.ID {
		// Transaksi outlet lain diperlakukan "tidak ditemukan" supaya keberadaannya tidak bocor (IDOR).
		return PaymentResult{}, ErrTransactionNotFound
	}

	if trx.Status == StatusPending {
		s.callPrincipal(ctx, trx)
	}

	status, err := s.currentStatus(ctx, trx.ID)
	if err != nil {
		return PaymentResult{}, err
	}
	return PaymentResult{TransactionID: trx.ID, Status: status}, nil
}

// HandleCallback memverifikasi callback lalu meneruskannya ke ApplyFinalStatus.
// Callback yang ditolak tidak pernah mengubah status (skenario 6).
func (s *Service) HandleCallback(ctx context.Context, rawBody []byte, signatureHex string) (Outcome, error) {
	if !signature.Verify(s.callbackSecret, rawBody, signatureHex) {
		return "", ErrInvalidSignature
	}

	var payload CallbackPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return "", ErrInvalidCallbackPayload
	}
	if payload.EventID == "" || payload.Reference == "" {
		return "", ErrInvalidCallbackPayload
	}
	if !payload.Status.IsFinal() {
		return "", ErrInvalidCallbackStatus
	}

	trx, err := s.repo.TransactionByID(ctx, payload.Reference)
	if err != nil {
		return "", err
	}
	if payload.Amount != trx.Amount {
		return "", ErrCallbackAmountMismatch
	}

	outcome, err := s.repo.ApplyFinalStatus(ctx, trx.ID, payload.Status, SourceCallback, payload.EventID, rawBody)
	if err != nil {
		return "", err
	}
	if outcome == OutcomeConflict {
		log.Printf("conflicting callback %s for %s recorded for review", payload.EventID, trx.ID)
	}
	return outcome, nil
}
