// Command adapter menjalankan Adapter Principal: payment API untuk channel,
// endpoint retry, dan endpoint callback dari principal.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/firhanaf/bimasakti-payment-adapter/internal/config"
	"github.com/firhanaf/bimasakti-payment-adapter/internal/payment"
)

func main() {
	config.LoadDotEnv(".env")

	dbURL := config.Must("DATABASE_URL")
	secret := []byte(config.Must("CALLBACK_SECRET"))
	addr := config.Get("ADAPTER_ADDR", ":8080")
	principalURL := config.Get("PRINCIPAL_BASE_URL", "http://localhost:9090")
	principalTimeout := config.Duration("PRINCIPAL_TIMEOUT", "2s")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("ping database: %v", err)
	}

	repo := payment.NewRepository(pool)
	principal := payment.NewHTTPPrincipalClient(principalURL, principalTimeout)
	svc := payment.NewService(repo, principal, secret)

	mux := http.NewServeMux()
	payment.NewHandler(svc).Register(mux)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("adapter listening on %s (principal: %s, timeout: %s)", addr, principalURL, principalTimeout)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	log.Print("adapter stopped")
}
