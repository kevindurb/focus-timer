package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"io"
)

// vaultVersion prefixes every ciphertext so a future key or algorithm can be
// introduced without guessing how a stored value was produced.
const vaultVersion byte = 1

// ErrTampered is returned when a stored ciphertext fails authentication.
var ErrTampered = fmt.Errorf("ciphertext failed authentication")

// Vault encrypts small secrets at rest with AES-256-GCM.
type Vault struct {
	aead cipher.AEAD
}

// NewVault builds a vault from a 32-byte key.
func NewVault(key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("token encryption key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

// Encrypt returns version || nonce || ciphertext. A fresh random nonce is used
// for every record.
func (v *Vault) Encrypt(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	out := make([]byte, 0, 1+len(nonce)+len(plaintext)+v.aead.Overhead())
	out = append(out, vaultVersion)
	out = append(out, nonce...)
	out = v.aead.Seal(out, nonce, plaintext, nil)
	return out, nil
}

// Decrypt reverses Encrypt and rejects any tampered or unknown-version value.
func (v *Vault) Decrypt(blob []byte) ([]byte, error) {
	nonceSize := v.aead.NonceSize()
	if len(blob) < 1+nonceSize+v.aead.Overhead() {
		return nil, ErrTampered
	}
	if blob[0] != vaultVersion {
		return nil, fmt.Errorf("unsupported token vault version %d", blob[0])
	}
	nonce := blob[1 : 1+nonceSize]
	ciphertext := blob[1+nonceSize:]
	plaintext, err := v.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, ErrTampered
	}
	return plaintext, nil
}
