// Package errs задаёт ошибки, которые RPC преобразует в коды ответа.
package errs

// Kind это вид ошибки. Константы сравнивают через errors.Is.
type Kind string

func (k Kind) Error() string { return string(k) }

const (
	Invalid         Kind = "invalid argument"
	NotFound        Kind = "not found"
	Conflict        Kind = "conflict"
	Denied          Kind = "permission denied"
	Unauthenticated Kind = "unauthenticated"
	Exhausted       Kind = "resource exhausted"
	Unavailable     Kind = "unavailable"
)
