// Package vault seals secrets with a random data-encryption key (DEK).
// The DEK is wrapped by an argon2id key derived from the login password and
// lives in memory only after login.
package vault

import (
	"crypto/rand"
	"errors"
	"runtime/debug"
	"sync"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const KeySize = chacha20poly1305.KeySize

var (
	ErrLocked = errors.New("vault locked")
	ErrOpen   = errors.New("vault: decryption failed")
)

// checkPlain is sealed with the DEK so a DEK from a key file can be verified.
var checkPlain = []byte("jumpdeck")

type Vault struct {
	mu  sync.RWMutex
	dek []byte
}

func (v *Vault) Unlocked() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.dek != nil
}

func (v *Vault) DEK() ([]byte, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.dek == nil {
		return nil, ErrLocked
	}
	return v.dek, nil
}

func (v *Vault) Unlock(dek []byte) {
	v.mu.Lock()
	v.dek = dek
	v.mu.Unlock()
}

func (v *Vault) Seal(plain []byte) ([]byte, error) {
	dek, err := v.DEK()
	if err != nil {
		return nil, err
	}
	return Seal(dek, plain), nil
}

func (v *Vault) Open(sealed []byte) ([]byte, error) {
	dek, err := v.DEK()
	if err != nil {
		return nil, err
	}
	return Open(dek, sealed)
}

// KEK derives the key-encryption key from the password (OWASP argon2id minimum; keeps RSS low).
func KEK(password string, salt []byte) []byte {
	k := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, KeySize)
	debug.FreeOSMemory() // return argon2's 19 MiB scratch now; keeps idle RSS under target
	return k
}

func NewKey() []byte {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func Seal(key, plain []byte) []byte {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		panic(err)
	}
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plain)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return aead.Seal(nonce, nonce, plain, nil)
}

func Open(key, sealed []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, ErrOpen
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}

// Wrapped is what gets persisted for the login password.
type Wrapped struct{ Salt, WrappedDEK, DEKCheck []byte }

// Create makes a fresh DEK wrapped by password.
func Create(password string) (dek []byte, w Wrapped) {
	dek = NewKey()
	w = Rewrap(password, dek)
	w.DEKCheck = Seal(dek, checkPlain)
	return dek, w
}

// Rewrap wraps an existing DEK under a new password (DEKCheck unchanged, left empty).
func Rewrap(password string, dek []byte) Wrapped {
	salt := NewKey()[:16]
	return Wrapped{Salt: salt, WrappedDEK: Seal(KEK(password, salt), dek)}
}

// Unwrap returns the DEK; ErrOpen means wrong password.
func Unwrap(password string, salt, wrapped []byte) ([]byte, error) {
	return Open(KEK(password, salt), wrapped)
}

// Check reports whether dek matches the stored check value.
func Check(dek, check []byte) bool {
	_, err := Open(dek, check)
	return err == nil
}
