package vault

import (
	"bytes"
	"errors"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	dek, w := Create("correct horse")
	got, err := Unwrap("correct horse", w.Salt, w.WrappedDEK)
	if err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap: %v", err)
	}
	if !Check(dek, w.DEKCheck) {
		t.Fatal("check failed for right DEK")
	}
	if Check(NewKey(), w.DEKCheck) {
		t.Fatal("check passed for wrong DEK")
	}

	var v Vault
	if _, err := v.Seal([]byte("x")); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked seal: %v", err)
	}
	v.Unlock(dek)
	sealed, _ := v.Seal([]byte("secret key"))
	plain, err := v.Open(sealed)
	if err != nil || string(plain) != "secret key" {
		t.Fatalf("open: %q %v", plain, err)
	}

	w2 := Rewrap("new pass", dek)
	if got, err := Unwrap("new pass", w2.Salt, w2.WrappedDEK); err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("rewrap: %v", err)
	}
}

func TestWrongPassword(t *testing.T) {
	_, w := Create("right")
	if _, err := Unwrap("wrong", w.Salt, w.WrappedDEK); !errors.Is(err, ErrOpen) {
		t.Fatalf("want ErrOpen, got %v", err)
	}
}

func TestTampered(t *testing.T) {
	key := NewKey()
	sealed := Seal(key, []byte("hello"))
	sealed[len(sealed)-1] ^= 1
	if _, err := Open(key, sealed); !errors.Is(err, ErrOpen) {
		t.Fatalf("tampered ciphertext opened: %v", err)
	}
	if _, err := Open(key, []byte{1, 2}); !errors.Is(err, ErrOpen) {
		t.Fatalf("short ciphertext: %v", err)
	}
}
