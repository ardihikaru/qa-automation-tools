// Package configstore keeps editable configuration values sealed in the database
// (docs/designs/CONFIGURATION_AND_SECRETS.md). Values are AES-256-GCM sealed under the
// QATOOL_CONFIG_KEY with "scope|key" as additional authenticated data, so a ciphertext cannot be
// moved to another key or product. Nothing in this package logs or returns a value in an error.
package configstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// EnvKey names the bootstrap variable that holds the 32-byte key in base64.
const EnvKey = "QATOOL_CONFIG_KEY"

// NonceSize is the GCM nonce length stored per row.
const NonceSize = 12

var (
	// ErrNoKey means QATOOL_CONFIG_KEY is not set: storage is disabled.
	ErrNoKey = errors.New(EnvKey + " is not set")
	// ErrBadKey means QATOOL_CONFIG_KEY is not 32 bytes of base64.
	ErrBadKey = errors.New(EnvKey + " is invalid (want 32 random bytes in base64: openssl rand -base64 32)")
	// ErrUndecryptable means a sealed value failed authentication (wrong key, moved or tampered).
	ErrUndecryptable = errors.New("the stored value could not be decrypted")
)

// Key is the configuration key. Its bytes never leave the package.
type Key struct {
	aead cipher.AEAD
	id   string
}

// LoadKey parses the base64 value of QATOOL_CONFIG_KEY. Errors never contain the value.
func LoadKey(raw string) (*Key, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrNoKey
	}
	var b []byte
	var err error
	if b, err = base64.StdEncoding.DecodeString(raw); err != nil {
		if b, err = base64.RawStdEncoding.DecodeString(raw); err != nil {
			return nil, ErrBadKey
		}
	}
	if len(b) != 32 {
		return nil, ErrBadKey
	}
	return newKey(b)
}

func newKey(b []byte) (*Key, error) {
	block, err := aes.NewCipher(b)
	if err != nil {
		return nil, ErrBadKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrBadKey
	}
	sum := sha256.Sum256(append([]byte("qatool-config-key-id:"), b...))
	return &Key{aead: aead, id: hex.EncodeToString(sum[:])[:16]}, nil
}

// ID identifies the key in rows and in the API without revealing it.
func (k *Key) ID() string {
	if k == nil {
		return ""
	}
	return k.id
}

func aad(scope, key string) []byte { return []byte(scope + "|" + key) }

// Seal encrypts plaintext for (scope, key) with a fresh random nonce.
func (k *Key) Seal(scope, key string, plaintext []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, errors.New("configstore: no randomness for the nonce")
	}
	return nonce, k.aead.Seal(nil, nonce, plaintext, aad(scope, key)), nil
}

// Open decrypts a value sealed for (scope, key). Any mismatch returns ErrUndecryptable.
func (k *Key) Open(scope, key string, nonce, ciphertext []byte) ([]byte, error) {
	if len(nonce) != NonceSize {
		return nil, ErrUndecryptable
	}
	out, err := k.aead.Open(nil, nonce, ciphertext, aad(scope, key))
	if err != nil {
		return nil, ErrUndecryptable
	}
	return out, nil
}
