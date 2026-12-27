// Package id использует UUIDv7, чтобы сортировать записи по времени создания без отдельного ключа.
package id

import (
	"fmt"

	"github.com/google/uuid"

	"go.akarpov.ru/canaryguard/common/errs"
)

func New() string { return uuid.Must(uuid.NewV7()).String() }

// Parse приводит идентификатор из запроса к обычному виду. Всё, что не похоже
// на UUID, заведомо не существует, поэтому ошибка это errs.NotFound, а не сбой
// базы. what попадает в текст: «run 42: not found».
func Parse(what, s string) (string, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return "", fmt.Errorf("%s %q: %w", what, s, errs.NotFound)
	}
	return u.String(), nil
}
