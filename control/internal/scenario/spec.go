package scenario

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/distribution/reference"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/control/internal/secret"
)

// Limits ограничивает контейнер. Ноль значит «по умолчанию».
type Limits struct {
	CPUMillis int32
	MemoryMB  int32
	PIDs      int32
}

type Spec struct {
	Image          string
	Command        []string          `json:",omitempty"`
	Env            map[string]string `json:",omitempty"`
	Limits         Limits
	Timeout        time.Duration
	SilenceTimeout time.Duration
}

const (
	maxEnv     = 64 << 10
	maxCommand = 32 << 10

	defaultTimeout = 2 * time.Minute
	defaultSilence = time.Minute
	minTimeout     = 5 * time.Second
	maxTimeout     = 30 * time.Minute

	reservedPrefix = "CANARY_"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Normalize заполняет незаданное и проверяет остальное. Ошибка называет поле и
// предел, её показывают человеку.
func (s Spec) Normalize() (Spec, error) {
	s.Image = strings.TrimSpace(s.Image)
	if s.Image == "" {
		return Spec{}, fmt.Errorf("image is empty: %w", errs.Invalid)
	}
	if _, err := reference.ParseNormalizedNamed(s.Image); err != nil {
		return Spec{}, fmt.Errorf("image %q is not valid, %v: %w", s.Image, err, errs.Invalid)
	}
	if n := size(s.Command); n > maxCommand {
		return Spec{}, fmt.Errorf("command is %d bytes, limit %d: %w", n, maxCommand, errs.Invalid)
	}
	for _, f := range []struct {
		name          string
		value         *int32
		def, min, max int32
	}{
		{"cpu_millis", &s.Limits.CPUMillis, 500, 100, 4000},
		{"memory_mb", &s.Limits.MemoryMB, 256, 64, 4096},
		{"pids", &s.Limits.PIDs, 128, 16, 1024},
	} {
		if *f.value == 0 {
			*f.value = f.def
		}
		if *f.value < f.min || *f.value > f.max {
			return Spec{}, fmt.Errorf("%s is %d, want %d to %d: %w", f.name, *f.value, f.min, f.max, errs.Invalid)
		}
	}
	if s.Timeout == 0 {
		s.Timeout = defaultTimeout
	}
	if s.Timeout < minTimeout || s.Timeout > maxTimeout {
		return Spec{}, fmt.Errorf("timeout is %v, want %v to %v: %w", s.Timeout, minTimeout, maxTimeout, errs.Invalid)
	}
	if s.SilenceTimeout == 0 {
		s.SilenceTimeout = min(defaultSilence, s.Timeout)
	}
	if s.SilenceTimeout < minTimeout || s.SilenceTimeout > s.Timeout {
		return Spec{}, fmt.Errorf("silence_timeout is %v, want %v to timeout, %v: %w", s.SilenceTimeout, minTimeout, s.Timeout, errs.Invalid)
	}
	for name, value := range s.Env {
		if !envName.MatchString(name) {
			return Spec{}, fmt.Errorf("variable name %q must be letters, digits and underscore: %w", name, errs.Invalid)
		}
		if strings.HasPrefix(name, reservedPrefix) {
			return Spec{}, fmt.Errorf("variable %s: names starting with %s are set by the platform: %w", name, reservedPrefix, errs.Invalid)
		}
		if strings.ContainsRune(value, 0) {
			return Spec{}, fmt.Errorf("variable %s contains a zero byte: %w", name, errs.Invalid)
		}
		// Есть ли сам секрет, не проверяем: его могут завести позже.
		if _, err := secret.Expand(value, func(string) (string, error) { return "", nil }); err != nil {
			return Spec{}, fmt.Errorf("variable %s: %w", name, err)
		}
	}
	return s, checkEnvSize(s.Env)
}

func checkEnvSize(env map[string]string) error {
	total := 0
	for k, v := range env {
		total += len(k) + len(v) + 2 // знак равенства и конец строки
	}
	if total > maxEnv {
		return fmt.Errorf("variables take %d bytes, limit %d: %w", total, maxEnv, errs.Invalid)
	}
	return nil
}

func size(items []string) int {
	total := 0
	for _, s := range items {
		total += len(s) + 1
	}
	return total
}
