// Package load измеряет задержки приёма и управления под нагрузкой.
package load

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/id"
)

// Canary это выдуманный запуск с настоящим токеном.
type Canary struct {
	RunID string `json:"run"`
	Token string `json:"token"`
}

// NewCanaries выпускает токены. Закрытый ключ нужен только для этого, поэтому
// токены делают на сервере, а нагрузку дают с другой машины.
func NewCanaries(privateKey string, n int, ttl time.Duration) ([]Canary, error) {
	signer, err := auth.NewSigner(privateKey)
	if err != nil {
		return nil, err
	}
	project, scenario := id.New(), id.New()
	out := make([]Canary, n)
	for i := range out {
		run := id.New()
		token, err := signer.Sign(auth.ForRun(run, project, scenario), ttl)
		if err != nil {
			return nil, err
		}
		out[i] = Canary{run, token}
	}
	return out, nil
}

func ReadCanaries(path string) ([]Canary, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Canary
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no tokens", path)
	}
	return out, nil
}
