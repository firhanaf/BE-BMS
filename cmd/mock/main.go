// Command mock menjalankan Mock Principal di port terpisah.
package main

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/config"
	"github.com/firhanaf/bimasakti-payment-adapter/internal/mock"
)

func main() {
	config.LoadDotEnv(".env")

	addr := config.Get("MOCK_ADDR", ":9090")
	callbackURL := config.Get("ADAPTER_CALLBACK_URL", "http://localhost:8080/callbacks/principal")
	secret := []byte(config.Must("CALLBACK_SECRET"))
	// Lama diam di mode timeout_after_record. Harus lebih besar dari PRINCIPAL_TIMEOUT adapter.
	sleep := config.Duration("MOCK_TIMEOUT_SLEEP", "5s")

	mux := http.NewServeMux()
	mock.NewServer(secret, callbackURL, sleep).Register(mux)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("mock principal listening on %s (callback: %s)", addr, callbackURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
