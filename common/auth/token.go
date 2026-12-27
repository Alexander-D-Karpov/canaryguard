package auth

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"go.akarpov.ru/canaryguard/common/errs"
)

type claims struct {
	jwt.RegisteredClaims
	Principal Principal `json:"cg"`
}

// Signer выпускает токены. Закрытый ключ есть только у control и scheduler.
type Signer struct{ key ed25519.PrivateKey }

// NewSigner принимает 32 байта в base64 из TOKEN_PRIVATE_KEY.
func NewSigner(encoded string) (*Signer, error) {
	seed, err := decodeKey(encoded, ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("token private key: %w", err)
	}
	return &Signer{ed25519.NewKeyFromSeed(seed)}, nil
}

func (s *Signer) Sign(p Principal, ttl time.Duration) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims{
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		Principal: p,
	}).SignedString(s.key)
}

type Verifier struct {
	key    ed25519.PublicKey
	parser *jwt.Parser
}

// NewVerifier принимает 32 байта в base64 из TOKEN_PUBLIC_KEY.
func NewVerifier(encoded string) (*Verifier, error) {
	key, err := decodeKey(encoded, ed25519.PublicKeySize)
	if err != nil {
		return nil, fmt.Errorf("token public key: %w", err)
	}
	return &Verifier{
		key: key,
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
			jwt.WithExpirationRequired(),
		),
	}, nil
}

// Verify возвращает того, на кого выписан токен. У nil не подходит ни один: так
// устроен агент, он принимает только свои ключи.
func (v *Verifier) Verify(token string) (Principal, error) {
	if v == nil {
		return Principal{}, fmt.Errorf("token is not valid: %w", errs.Unauthenticated)
	}
	var c claims
	if _, err := v.parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return v.key, nil }); err != nil {
		return Principal{}, fmt.Errorf("token is not valid: %w", errs.Unauthenticated)
	}
	return c.Principal, nil
}

func decodeKey(encoded string, size int) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(raw) != size {
		return nil, fmt.Errorf("%d bytes, want %d", len(raw), size)
	}
	return raw, nil
}
