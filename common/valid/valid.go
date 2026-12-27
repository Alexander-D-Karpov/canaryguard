package valid

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.akarpov.ru/canaryguard/common/errs"
)

const maxName = 100

var pool = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// Name убирает пробелы по краям и требует от 1 до 100 символов.
func Name(s string) (string, error) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n == 0 || n > maxName {
		return "", fmt.Errorf("name must be 1 to %d characters: %w", maxName, errs.Invalid)
	}
	return s, nil
}

func Pool(s string) error {
	if !pool.MatchString(s) {
		return fmt.Errorf("pool %q must be 1 to 32 characters a-z, 0-9 and dash: %w", s, errs.Invalid)
	}
	return nil
}
