// Package secret encrypts personal columns before they are written to Postgres, so a copy of the
// database (a backup, a replica, a stolen disk) does not hold them in the clear. Disk encryption by
// the database host is a separate layer and should be on as well.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
)

const version = 1 // first byte of every sealed value, so the key or cipher can change later

type Box struct{ aead cipher.AEAD }

func New(key []byte) (*Box, error) {
	block, err := aes.NewCipher(key) // 32 bytes selects AES-256
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext. The column name is bound in, so a value cannot be moved to another column.
func (b *Box) Seal(column string, plaintext []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{version}, nonce...)
	return b.aead.Seal(out, nonce, plaintext, []byte(column)), nil
}

func (b *Box) Open(column string, sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, nil
	}
	size := b.aead.NonceSize()
	if len(sealed) < 1+size || sealed[0] != version {
		return nil, errors.New("secret: not a sealed value")
	}
	return b.aead.Open(nil, sealed[1:1+size], sealed[1+size:], []byte(column))
}

func (b *Box) SealString(column, text string) ([]byte, error) {
	if text == "" {
		return nil, nil
	}
	return b.Seal(column, []byte(text))
}

func (b *Box) OpenString(column string, sealed []byte) (string, error) {
	plain, err := b.Open(column, sealed)
	return string(plain), err
}
