// Package mock adalah Mock Principal: simulasi biller yang perilakunya bisa diatur
// per billId dari test maupun dari endpoint kontrol.
package mock

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/signature"
)

// Mode menentukan cara mock menjawab payment untuk sebuah billId.
type Mode string

const (
	ModeSuccess            Mode = "success"              // catat SUCCESS, jawab langsung (default)
	ModeFailed             Mode = "failed"               // catat FAILED, jawab langsung
	ModePending            Mode = "pending"              // catat PENDING, hasil final dikirim lewat callback
	ModeTimeoutAfterRecord Mode = "timeout_after_record" // catat SUCCESS, lalu diam lebih lama dari timeout adapter (skenario 3)
	ModeHold               Mode = "hold"                 // catat PENDING, tahan response sampai Release (skenario 5)
)

// statusFor: status yang dicatat mock untuk tiap mode. Di mode timeout pembayaran
// tercatat SUCCESS, sehingga retry dengan reference yang sama langsung mendapat SUCCESS.
func statusFor(m Mode) (string, bool) {
	switch m {
	case ModeSuccess, ModeTimeoutAfterRecord:
		return "SUCCESS", true
	case ModeFailed:
		return "FAILED", true
	case ModePending, ModeHold:
		return "PENDING", true
	default:
		return "", false
	}
}

type payment struct {
	Reference string `json:"reference"`
	BillID    string `json:"billId"`
	Amount    int64  `json:"amount"`
	Status    string `json:"status"`
}

type Server struct {
	mu        sync.Mutex
	payments  map[string]payment       // key: reference. Jumlah entri = jumlah pembayaran yang diproses.
	behaviors map[string]Mode          // key: billId
	holds     map[string]chan struct{} // key: billId. Ditutup oleh Release untuk melepas response.
	arrivals  map[string]chan struct{} // key: billId. Ditutup saat request ModeHold tiba (untuk sinkronisasi test).

	secret      []byte
	callbackURL string
	sleep       time.Duration // lama diam di ModeTimeoutAfterRecord
	client      *http.Client
}

func NewServer(secret []byte, callbackURL string, sleep time.Duration) *Server {
	return &Server{
		payments:    make(map[string]payment),
		behaviors:   make(map[string]Mode),
		holds:       make(map[string]chan struct{}),
		arrivals:    make(map[string]chan struct{}),
		secret:      secret,
		callbackURL: callbackURL,
		sleep:       sleep,
		client:      &http.Client{Timeout: 10 * time.Second},
	}
}

func (s *Server) Register(mux *http.ServeMux) {
	// Kontrak principal.
	mux.HandleFunc("POST /principal/payments", s.handlePayment)
	mux.HandleFunc("GET /principal/stats", s.handleStats)

	// Endpoint kontrol untuk demo manual (test memakai method Go yang sama secara langsung).
	mux.HandleFunc("POST /mock/behaviors", s.handleSetBehavior)  // {"billId":"BILL-001","mode":"hold"}
	mux.HandleFunc("POST /mock/release", s.handleRelease)        // {"billId":"BILL-001"}
	mux.HandleFunc("POST /mock/callbacks", s.handleSendCallback) // {"reference":"TRX-..","status":"FAILED","eventId":"EVT-1"}
}

// SetCallbackURL dipakai test, karena URL adapter baru diketahui setelah adapter jalan.
func (s *Server) SetCallbackURL(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callbackURL = url
}

func (s *Server) handlePayment(w http.ResponseWriter, r *http.Request) {
	var req payment
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Reference == "" || req.BillID == "" || req.Amount <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payment request"})
		return
	}

	// Cek dan catat di bawah lock yang SAMA: dua request bersamaan dengan reference
	// yang sama tidak bisa sama-sama lolos sebagai pembayaran baru.
	s.mu.Lock()
	if existing, ok := s.payments[req.Reference]; ok {
		s.mu.Unlock()
		if existing.BillID != req.BillID || existing.Amount != req.Amount {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "reference reused with a different payload"})
			return
		}
		// Reference + payload sama: kembalikan hasil yang sudah tercatat, tanpa pembayaran baru.
		writeJSON(w, http.StatusOK, existing)
		return
	}

	mode := s.behaviors[req.BillID]
	if mode == "" {
		mode = ModeSuccess
	}
	status, _ := statusFor(mode)
	req.Status = status
	s.payments[req.Reference] = req

	hold := s.holds[req.BillID]
	if arrived, ok := s.arrivals[req.BillID]; ok {
		close(arrived)
		delete(s.arrivals, req.BillID)
	}
	s.mu.Unlock()

	// Perilaku khusus dijalankan DI LUAR lock supaya request lain tidak ikut tertahan.
	switch mode {
	case ModeTimeoutAfterRecord:
		select {
		case <-time.After(s.sleep):
		case <-r.Context().Done():
			return // adapter sudah menyerah (timeout); pembayaran tetap tercatat
		}
	case ModeHold:
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, req)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"processedPayments": s.PaymentCount()})
}

func (s *Server) handleSetBehavior(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BillID string `json:"billId"`
		Mode   Mode   `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.BillID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "billId and mode are required"})
		return
	}
	if _, ok := statusFor(body.Mode); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown mode"})
		return
	}
	s.SetBehavior(body.BillID, body.Mode)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BillID string `json:"billId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.BillID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "billId is required"})
		return
	}
	s.Release(body.BillID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSendCallback(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reference string `json:"reference"`
		Status    string `json:"status"`
		EventID   string `json:"eventId"`
		Amount    int64  `json:"amount"` // opsional; 0 = pakai amount yang tercatat
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Reference == "" || body.EventID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reference, status and eventId are required"})
		return
	}
	code, err := s.SendCallback(r.Context(), body.Reference, body.Status, body.EventID, body.Amount)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"adapterStatusCode": code})
}

// PaymentCount = jumlah pembayaran unik yang diproses mock.
func (s *Server) PaymentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.payments)
}

// SetBehavior mengatur mode untuk billId. Untuk ModeHold disiapkan channel hold dan arrival.
func (s *Server) SetBehavior(billID string, mode Mode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behaviors[billID] = mode
	if mode == ModeHold {
		s.holds[billID] = make(chan struct{})
		s.arrivals[billID] = make(chan struct{})
	}
}

// Arrived mengembalikan channel yang ditutup saat request ModeHold untuk billId tiba di mock.
// Mengembalikan nil kalau tidak ada hold yang menunggu.
func (s *Server) Arrived(billID string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arrivals[billID]
}

// Release melepas response yang sedang ditahan untuk billId. Aman dipanggil berulang.
func (s *Server) Release(billID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch, ok := s.holds[billID]; ok {
		close(ch)
		delete(s.holds, billID) // dihapus supaya tidak di-close dua kali (panic)
	}
}

// SendCallback mengirim callback bertanda tangan ke adapter dan mengembalikan status code-nya.
// Bisa dipanggil berulang untuk mensimulasikan principal yang mengirim ulang callback.
// amount = 0 berarti memakai amount yang tercatat untuk reference tersebut.
func (s *Server) SendCallback(ctx context.Context, reference, status, eventID string, amount int64) (int, error) {
	s.mu.Lock()
	recorded, ok := s.payments[reference]
	callbackURL := s.callbackURL
	s.mu.Unlock()

	if amount == 0 {
		if !ok {
			return 0, fmt.Errorf("unknown reference %q and no amount given", reference)
		}
		amount = recorded.Amount
	}

	raw, err := json.Marshal(struct {
		EventID   string `json:"eventId"`
		Reference string `json:"reference"`
		Status    string `json:"status"`
		Amount    int64  `json:"amount"`
	}{eventID, reference, status, amount})
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, callbackURL, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", signature.Sign(s.secret, raw))

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
