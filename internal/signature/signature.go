// Package signature menangani HMAC-SHA256 untuk callback principal.
// Dipakai dua pihak: adapter (verifikasi) dan mock principal (menandatangani).
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Sign menghasilkan HMAC-SHA256 dari raw body, dalam format hex.
// Yang ditandatangani adalah byte persis yang dikirim.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify mengecek signature hex terhadap raw body.
// Perbandingan memakai hmac.Equal (constant-time), bukan ==.
func Verify(secret, body []byte, signatureHex string) bool {
	got, err := hex.DecodeString(signatureHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}
