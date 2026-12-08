package payment

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
)

const maxBodyBytes = 1 << 20 // 1 MiB

// Handler hanya mengurus HTTP: baca request, panggil service, tulis response.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register memakai pola routing Go 1.22+ ("METHOD /path/{param}").
// Method lain ke path yang sama otomatis dibalas 405 oleh ServeMux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /payments", h.createPayment)
	mux.HandleFunc("POST /payments/{id}/retry", h.retryPayment)
	mux.HandleFunc("POST /callbacks/principal", h.principalCallback)
}

func (h *Handler) createPayment(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, ErrUnauthorized)
		return
	}
	key := r.Header.Get("Idempotency-Key")

	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	var req PaymentRequest
	// amount desimal (60000.5) atau string ("60000") otomatis gagal karena Amount bertipe int64.
	if err := dec.Decode(&req); err != nil {
		writeError(w, ErrInvalidRequestBody)
		return
	}

	result, err := h.svc.CreatePayment(r.Context(), token, key, req)
	if err != nil {
		writeError(w, err)
		return
	}
	if result.Created {
		writeJSON(w, http.StatusCreated, result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) retryPayment(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(w, ErrUnauthorized)
		return
	}

	result, err := h.svc.Retry(r.Context(), token, r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) principalCallback(w http.ResponseWriter, r *http.Request) {
	// Body dibaca SEKALI: byte yang sama dipakai untuk HMAC dan JSON.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, ErrInvalidCallbackPayload)
		return
	}

	outcome, err := h.svc.HandleCallback(r.Context(), raw, r.Header.Get("X-Signature"))
	if err != nil {
		writeError(w, err)
		return
	}
	// APPLIED, DUPLICATE, dan CONFLICT semuanya 200: callback sah sudah diterima.
	writeJSON(w, http.StatusOK, map[string]string{"outcome": string(outcome)})
}

// bearerToken mengambil token dari header "Authorization: Bearer <token>".
func bearerToken(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// Header harus di-set sebelum WriteHeader; setelah itu header sudah terkirim.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError memetakan error domain ke kode HTTP.
func writeError(w http.ResponseWriter, err error) {
	var status int
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrInvalidSignature):
		status = http.StatusUnauthorized
	case errors.Is(err, ErrInvalidRequestBody),
		errors.Is(err, ErrMissingIdempotencyKey),
		errors.Is(err, ErrInvalidAmount),
		errors.Is(err, ErrInvalidCallbackPayload):
		status = http.StatusBadRequest
	case errors.Is(err, ErrBillForbidden):
		status = http.StatusForbidden
	case errors.Is(err, ErrBillNotFound), errors.Is(err, ErrTransactionNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrIdempotencyConflict), errors.Is(err, ErrBillHasActiveTransaction):
		status = http.StatusConflict
	case errors.Is(err, ErrAmountMismatch),
		errors.Is(err, ErrCallbackAmountMismatch),
		errors.Is(err, ErrInvalidCallbackStatus):
		status = http.StatusUnprocessableEntity
	default:
		// Jangan bocorkan detail error internal (misalnya pesan SQL) ke client.
		log.Printf("internal error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
