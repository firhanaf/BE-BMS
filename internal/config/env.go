// Package config membaca konfigurasi dari environment variable,
// dengan dukungan file .env sederhana supaya mudah dijalankan di Windows maupun Linux.
package config

import (
	"bufio"
	"log"
	"os"
	"strings"
	"time"
)

// LoadDotEnv membaca file KEY=VALUE (baris kosong dan komentar # diabaikan).
// Environment variable yang sudah di-set TIDAK ditimpa. File yang tidak ada diabaikan.
func LoadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
}

// Get mengembalikan nilai env, atau def kalau kosong.
func Get(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Must mengembalikan nilai env, atau menghentikan program kalau kosong.
func Must(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("environment variable %s is required (lihat .env.example)", key)
	}
	return v
}

// Duration membaca env sebagai time.Duration (contoh: "2s", "300ms").
func Duration(key, def string) time.Duration {
	d, err := time.ParseDuration(Get(key, def))
	if err != nil {
		log.Fatalf("invalid duration for %s: %v", key, err)
	}
	return d
}
