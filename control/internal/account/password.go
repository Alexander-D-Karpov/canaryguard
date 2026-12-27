package account

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"

	"golang.org/x/crypto/argon2"
)

// Параметры argon2id из рекомендаций OWASP: 19 МБ памяти, два прохода.
const (
	argonTime   = 2
	argonMemory = 19 << 10
	argonLanes  = 1
	argonKey    = 32
	argonSalt   = 16
)

var b64 = base64.RawStdEncoding

func hashPassword(password string) string {
	salt := make([]byte, argonSalt)
	rand.Read(salt)
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonLanes, argonKey)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonLanes, b64.EncodeToString(salt), b64.EncodeToString(key))
}

func checkPassword(hash, password string) bool {
	var version, memory, passes int
	var lanes uint8
	var rest string
	if _, err := fmt.Sscanf(hash, "$argon2id$v=%d$m=%d,t=%d,p=%d$%s", &version, &memory, &passes, &lanes, &rest); err != nil {
		return false
	}
	saltText, keyText, ok := cut(rest)
	if !ok {
		return false
	}
	salt, err := b64.DecodeString(saltText)
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(keyText)
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, uint32(passes), uint32(memory), lanes, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func cut(s string) (salt, key string, ok bool) {
	for i := range len(s) {
		if s[i] == '$' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}
