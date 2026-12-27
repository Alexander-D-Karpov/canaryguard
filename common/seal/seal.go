// Package seal шифрует секреты перед записью в базу (AES-256-GCM).
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
)

type Key struct{ aead cipher.AEAD }

// New принимает 32 байта в base64, их печатает команда cg-keys.
func New(encoded string) (*Key, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode seal key: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("seal key is %d bytes, want 32", len(raw))
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Key{aead}, nil
}

// Seal шифрует value. Строка where привязывает шифротекст к месту хранения,
// например "secret/<проект>/<имя>": переставленная в другую запись, она не
// расшифруется.
func (k *Key) Seal(value []byte, where string) []byte {
	return k.aead.Seal(nil, nil, value, []byte(where))
}

func (k *Key) Open(sealed []byte, where string) ([]byte, error) {
	value, err := k.aead.Open(nil, nil, sealed, []byte(where))
	if err != nil {
		return nil, errors.New("sealed value is damaged or uses another key")
	}
	return value, nil
}
