// Package test berisi test end-to-end lewat HTTP untuk 7 skenario wajib.
// Test memakai PostgreSQL asli (TEST_DATABASE_URL), karena jaminan concurrency
// datang dari constraint dan UPDATE bersyarat di database.
package test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/config"
	"github.com/firhanaf/bimasakti-payment-adapter/internal/mock"
	"github.com/firhanaf/bimasakti-payment-adapter/internal/payment"
	"github.com/firhanaf/bimasakti-payment-adapter/internal/signature"
)

const (
	testToken  = "test-token-outlet-001" // sama dengan db/seed.sql
	testSecret = "test-callback-secret"
)

type testEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	mock    *mock.Server
	mockSrv *httptest.Server
	adapter *httptest.Server
	client  *http.Client
}

type envOptions struct {
	principalTimeout time.Duration // timeout HTTP adapter -> mock
	mockSleep        time.Duration // lama diam mock di ModeTimeoutAfterRecord
}

func defaultOptions() envOptions {
	return envOptions{principalTimeout: 5 * time.Second, mockSleep: 3 * time.Second}
}

// setup menyiapkan database bersih + seed, mock, dan adapter untuk SATU skenario.
func setup(t *testing.T, opts envOptions) *testEnv {
	t.Helper()

	config.LoadDotEnv("../.env")
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL belum di-set (lihat README)")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping test database: %v", err)
	}

	// Pasang skema kalau database test masih kosong, lalu reset + seed.
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.transactions') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("check schema: %v", err)
	}
	if !exists {
		execSQLFile(t, pool, "../db/schema.sql")
	}
	execSQLFile(t, pool, "../db/seed.sql")

	m := mock.NewServer([]byte(testSecret), "", opts.mockSleep)
	mockMux := http.NewServeMux()
	m.Register(mockMux)
	mockSrv := httptest.NewServer(mockMux)

	repo := payment.NewRepository(pool)
	principal := payment.NewHTTPPrincipalClient(mockSrv.URL, opts.principalTimeout)
	svc := payment.NewService(repo, principal, []byte(testSecret))
	adapterMux := http.NewServeMux()
	payment.NewHandler(svc).Register(adapterMux)
	adapter := httptest.NewServer(adapterMux)

	m.SetCallbackURL(adapter.URL + "/callbacks/principal")

	t.Cleanup(func() {
		adapter.Close()
		mockSrv.Close()
		pool.Close()
	})

	return &testEnv{
		t:       t,
		pool:    pool,
		mock:    m,
		mockSrv: mockSrv,
		adapter: adapter,
		client:  &http.Client{Timeout: 15 * time.Second},
	}
}

// execSQLFile menjalankan file SQL per statement (dipisah ";").
// Komentar dibuang lebih dulu, karena komentar bisa berisi ";".
func execSQLFile(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for _, stmt := range strings.Split(stripComments(string(content)), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("exec %s: %v\n%s", path, err, stmt)
		}
	}
}

func stripComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// runConcurrently menjalankan fn sebanyak n kali dan melepasnya bersamaan
// lewat satu "garis start", lalu menunggu semuanya selesai.
func runConcurrently(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
}

type paymentResponse struct {
	TransactionID string `json:"transactionId"`
	Status        string `json:"status"`
	Error         string `json:"error"`
}

// postPayment mengirim POST /payments. Aman dipanggil dari goroutine (tidak memanggil t.Fatal).
func (e *testEnv) postPayment(token, key, billID string, amount int64) (int, paymentResponse, error) {
	body, _ := json.Marshal(map[string]any{"billId": billID, "amount": amount})
	req, err := http.NewRequest(http.MethodPost, e.adapter.URL+"/payments", bytes.NewReader(body))
	if err != nil {
		return 0, paymentResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return e.doPayment(req)
}

func (e *testEnv) retryPayment(token, transactionID string) (int, paymentResponse, error) {
	req, err := http.NewRequest(http.MethodPost, e.adapter.URL+"/payments/"+transactionID+"/retry", nil)
	if err != nil {
		return 0, paymentResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return e.doPayment(req)
}

func (e *testEnv) doPayment(req *http.Request) (int, paymentResponse, error) {
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, paymentResponse{}, err
	}
	defer resp.Body.Close()
	var out paymentResponse
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, nil
}

// postCallback mengirim callback langsung ke adapter. sign=false untuk menguji signature salah.
func (e *testEnv) postCallback(eventID, reference, status string, amount int64, sign bool) (int, error) {
	raw, _ := json.Marshal(map[string]any{
		"eventId":   eventID,
		"reference": reference,
		"status":    status,
		"amount":    amount,
	})
	req, err := http.NewRequest(http.MethodPost, e.adapter.URL+"/callbacks/principal", bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	sig := strings.Repeat("0", 64) // signature hex yang pasti salah
	if sign {
		sig = signature.Sign([]byte(testSecret), raw)
	}
	req.Header.Set("X-Signature", sig)

	resp, err := e.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// mustPay membuat satu transaksi dan mengembalikan transactionId-nya.
func (e *testEnv) mustPay(key, billID string, amount int64) paymentResponse {
	e.t.Helper()
	code, res, err := e.postPayment(testToken, key, billID, amount)
	if err != nil {
		e.t.Fatalf("POST /payments: %v", err)
	}
	if code != http.StatusCreated {
		e.t.Fatalf("POST /payments: expected 201, got %d (%+v)", code, res)
	}
	return res
}

func (e *testEnv) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("count query failed: %v\n%s", err, query)
	}
	return n
}

// transitions = jumlah transisi ke status final untuk satu transaksi.
func (e *testEnv) transitions(transactionID string) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM transaction_status_history WHERE transaction_id = $1`, transactionID)
}

func (e *testEnv) conflicts(transactionID string) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM status_conflicts WHERE transaction_id = $1`, transactionID)
}

func (e *testEnv) status(transactionID string) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), `SELECT status FROM transactions WHERE id = $1`, transactionID).Scan(&s); err != nil {
		e.t.Fatalf("read status of %s: %v", transactionID, err)
	}
	return s
}

func expectEqual[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}
