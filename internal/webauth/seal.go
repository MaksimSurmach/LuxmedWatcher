package webauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

// maxCookieSize bounds the work done on an untrusted cookie before decryption.
const maxCookieSize = 3072

// sealer encrypts and authenticates small JSON values for cookies with
// AES-256-GCM. Each purpose derives its own key from the configured secret, and
// the cookie name is bound as additional data so one cookie cannot stand in for
// another.
type sealer struct {
	aead cipher.AEAD
}

func newSealer(secret []byte, purpose string) (sealer, error) {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("luxmed-web/v1/" + purpose))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return sealer{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return sealer{}, err
	}
	return sealer{aead: aead}, nil
}

func (s sealer) seal(name string, value any) (string, error) {
	plain, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	size := s.aead.NonceSize()
	nonce := make([]byte, size, size+len(plain)+s.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(name))), nil
}

func (s sealer) open(name, text string, target any) bool {
	if text == "" || len(text) > maxCookieSize {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	size := s.aead.NonceSize()
	if err != nil || len(raw) < size+s.aead.Overhead() {
		return false
	}
	plain, err := s.aead.Open(nil, raw[:size], raw[size:], []byte(name))
	return err == nil && json.Unmarshal(plain, target) == nil
}
