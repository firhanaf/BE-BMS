package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/mock"
)

// Setiap skenario: seed baru -> jalankan lewat HTTP -> periksa status transaksi,
// jumlah transisi ke status final, dan jumlah pembayaran yang diproses di mock.

// Skenario 1 — Idempotency key: duplicate dan conflict. (Concurrency test untuk payment request.)
func TestScenario1_IdempotencyDuplicateAndConflict(t *testing.T) {
	env := setup(t, defaultOptions())

	type result struct {
		code int
		res  paymentResponse
		err  error
	}
	results := make([]result, 2)
	runConcurrently(2, func(i int) {
		code, res, err := env.postPayment(testToken, "pay-001", "BILL-001", 60000)
		results[i] = result{code, res, err}
	})

	created := 0
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("request %d: %v", i, r.err)
		}
		if r.code != http.StatusCreated && r.code != http.StatusOK {
			t.Fatalf("request %d: expected 2xx, got %d (%+v)", i, r.code, r.res)
		}
		if r.code == http.StatusCreated {
			created++
		}
	}
	trxID := results[0].res.TransactionID
	if trxID == "" || results[1].res.TransactionID != trxID {
		t.Fatalf("expected the same transactionId, got %q and %q", trxID, results[1].res.TransactionID)
	}
	expectEqual(t, "requests that created a transaction", created, 1)
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)

	// Variasi conflict: key yang sama untuk BILL-002, dan untuk BILL-001 dengan amount berbeda.
	code, _, err := env.postPayment(testToken, "pay-001", "BILL-002", 60000)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "same key, BILL-002", code, http.StatusConflict)

	code, _, err = env.postPayment(testToken, "pay-001", "BILL-001", 70000)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "same key, different amount", code, http.StatusConflict)

	expectEqual(t, "transactions in database", env.count(`SELECT count(*) FROM transactions`), 1)
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)
	expectEqual(t, "final status", env.status(trxID), "SUCCESS")
	expectEqual(t, "transitions to final status", env.transitions(trxID), 1)
}

// Skenario 2 — Tagihan sama, key berbeda.
func TestScenario2_SameBillDifferentKey(t *testing.T) {
	env := setup(t, defaultOptions())

	codes := make([]int, 2)
	keys := []string{"pay-A", "pay-B"}
	runConcurrently(2, func(i int) {
		code, _, err := env.postPayment(testToken, keys[i], "BILL-001", 60000)
		if err != nil {
			t.Errorf("request %d: %v", i, err)
		}
		codes[i] = code
	})

	accepted, conflicts := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			accepted++
		case http.StatusConflict:
			conflicts++
		}
	}
	expectEqual(t, "accepted requests", accepted, 1)
	expectEqual(t, "409 responses", conflicts, 1)
	expectEqual(t, "transactions for BILL-001", env.count(`SELECT count(*) FROM transactions WHERE bill_id = 'BILL-001'`), 1)
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)
}

// Skenario 3 — Timeout setelah pembayaran diproses, lalu retry dengan reference awal.
func TestScenario3_TimeoutAfterPaymentRecorded(t *testing.T) {
	env := setup(t, envOptions{principalTimeout: 300 * time.Millisecond, mockSleep: 3 * time.Second})
	env.mock.SetBehavior("BILL-001", mock.ModeTimeoutAfterRecord)

	res := env.mustPay("pay-001", "BILL-001", 60000)
	expectEqual(t, "status in response after timeout", res.Status, "PENDING")
	expectEqual(t, "status in database after timeout", env.status(res.TransactionID), "PENDING")
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)
	expectEqual(t, "transitions before retry", env.transitions(res.TransactionID), 0)

	code, retried, err := env.retryPayment(testToken, res.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "retry status code", code, http.StatusOK)
	expectEqual(t, "retry keeps the same reference", retried.TransactionID, res.TransactionID)
	expectEqual(t, "status after retry", retried.Status, "SUCCESS")
	expectEqual(t, "status in database after retry", env.status(res.TransactionID), "SUCCESS")
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)
	expectEqual(t, "transitions to final status", env.transitions(res.TransactionID), 1)
}

// Skenario 4 — Concurrent callbacks. (Concurrency test untuk callback.)
func TestScenario4_ConcurrentCallbacks(t *testing.T) {
	env := setup(t, defaultOptions())
	env.mock.SetBehavior("BILL-001", mock.ModePending)

	res := env.mustPay("pay-001", "BILL-001", 60000)
	expectEqual(t, "initial status", res.Status, "PENDING")

	codes := make([]int, 2)
	events := []string{"EVT-001", "EVT-002"}
	runConcurrently(2, func(i int) {
		code, err := env.postCallback(events[i], res.TransactionID, "FAILED", 60000, true)
		if err != nil {
			t.Errorf("callback %d: %v", i, err)
		}
		codes[i] = code
	})
	for i, c := range codes {
		expectEqual(t, "concurrent callback "+events[i], c, http.StatusOK)
	}
	expectEqual(t, "final status", env.status(res.TransactionID), "FAILED")
	expectEqual(t, "transitions to final status", env.transitions(res.TransactionID), 1)

	// Principal mengirim ulang callback: tetap 2xx tanpa perubahan baru.
	code, err := env.mock.SendCallback(context.Background(), res.TransactionID, "FAILED", "EVT-003", 0)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "duplicate callback", code, http.StatusOK)
	expectEqual(t, "status after duplicate", env.status(res.TransactionID), "FAILED")
	expectEqual(t, "transitions after duplicate", env.transitions(res.TransactionID), 1)
	expectEqual(t, "conflicts", env.conflicts(res.TransactionID), 0)
}

// Skenario 5 — Callback tiba sebelum HTTP response.
func TestScenario5_CallbackBeforeHTTPResponse(t *testing.T) {
	env := setup(t, defaultOptions()) // timeout adapter (5s) jauh di atas lama hold
	env.mock.SetBehavior("BILL-001", mock.ModeHold)
	arrived := env.mock.Arrived("BILL-001")

	type result struct {
		code int
		res  paymentResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, res, err := env.postPayment(testToken, "pay-001", "BILL-001", 60000)
		done <- result{code, res, err}
	}()

	// Tunggu sampai request benar-benar tertahan di mock.
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("payment request never reached the mock")
	}

	var trxID string
	if err := env.pool.QueryRow(context.Background(),
		`SELECT id FROM transactions WHERE bill_id = 'BILL-001'`).Scan(&trxID); err != nil {
		t.Fatalf("transaction should exist as PENDING before the principal call: %v", err)
	}

	code, err := env.postCallback("EVT-001", trxID, "SUCCESS", 60000, true)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "callback status code", code, http.StatusOK)
	expectEqual(t, "status after callback", env.status(trxID), "SUCCESS")

	// Lepas response PENDING yang tertahan; ia datang SETELAH callback.
	env.mock.Release("BILL-001")
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("payment request did not finish after release")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	expectEqual(t, "payment status code", r.code, http.StatusCreated)
	expectEqual(t, "status returned to channel", r.res.Status, "SUCCESS")
	expectEqual(t, "final status", env.status(trxID), "SUCCESS")
	expectEqual(t, "transitions to final status", env.transitions(trxID), 1)
	expectEqual(t, "conflicts (late PENDING is ignored, not a conflict)", env.conflicts(trxID), 0)
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 1)
}

// Skenario 6 — Invalid atau conflicting callback.
func TestScenario6_InvalidOrConflictingCallback(t *testing.T) {
	env := setup(t, defaultOptions())
	env.mock.SetBehavior("BILL-001", mock.ModePending)
	res := env.mustPay("pay-001", "BILL-001", 60000)

	cases := []struct {
		name      string
		eventID   string
		reference string
		amount    int64
		sign      bool
		want      int
	}{
		{"wrong signature", "EVT-001", res.TransactionID, 60000, false, http.StatusUnauthorized},
		{"unknown reference", "EVT-002", "TRX-UNKNOWN", 60000, true, http.StatusNotFound},
		{"different amount", "EVT-003", res.TransactionID, 70000, true, http.StatusUnprocessableEntity},
	}
	for _, c := range cases {
		code, err := env.postCallback(c.eventID, c.reference, "SUCCESS", c.amount, c.sign)
		if err != nil {
			t.Fatal(err)
		}
		expectEqual(t, c.name, code, c.want)
		expectEqual(t, "status after "+c.name, env.status(res.TransactionID), "PENDING")
	}
	expectEqual(t, "transitions after rejected callbacks", env.transitions(res.TransactionID), 0)

	code, err := env.postCallback("EVT-004", res.TransactionID, "SUCCESS", 60000, true)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "valid SUCCESS callback", code, http.StatusOK)
	expectEqual(t, "status", env.status(res.TransactionID), "SUCCESS")

	code, err = env.postCallback("EVT-005", res.TransactionID, "FAILED", 60000, true)
	if err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "conflicting FAILED callback", code, http.StatusOK)
	expectEqual(t, "status stays SUCCESS", env.status(res.TransactionID), "SUCCESS")
	expectEqual(t, "conflicts recorded", env.conflicts(res.TransactionID), 1)
	expectEqual(t, "transitions to final status", env.transitions(res.TransactionID), 1)
}

// Skenario 7 — Invalid amount atau token. Tidak ada request yang diteruskan ke principal.
func TestScenario7_InvalidAmountOrToken(t *testing.T) {
	env := setup(t, defaultOptions())

	cases := []struct {
		name   string
		token  string
		key    string
		amount int64
		want   int
	}{
		{"zero amount", testToken, "pay-zero", 0, http.StatusBadRequest},
		{"negative amount", testToken, "pay-negative", -60000, http.StatusBadRequest},
		{"amount differs from bill", testToken, "pay-diff", 70000, http.StatusUnprocessableEntity},
		{"invalid token", "wrong-token", "pay-token", 60000, http.StatusUnauthorized},
		{"missing token", "", "pay-no-token", 60000, http.StatusUnauthorized},
	}
	for _, c := range cases {
		code, _, err := env.postPayment(c.token, c.key, "BILL-001", c.amount)
		if err != nil {
			t.Fatal(err)
		}
		expectEqual(t, c.name, code, c.want)
	}

	expectEqual(t, "transactions in database", env.count(`SELECT count(*) FROM transactions`), 0)
	expectEqual(t, "payments processed by mock", env.mock.PaymentCount(), 0)
}
