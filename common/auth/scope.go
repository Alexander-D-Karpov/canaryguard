package auth

import (
	"fmt"
	"slices"

	"go.akarpov.ru/canaryguard/common/errs"
)

type Scope string

const (
	AccountRead    Scope = "account:read"
	KeysRead       Scope = "keys:read"
	KeysWrite      Scope = "keys:write"
	ProjectsRead   Scope = "projects:read"
	ProjectsWrite  Scope = "projects:write"
	ScenariosRead  Scope = "scenarios:read"
	ScenariosWrite Scope = "scenarios:write"
	SecretsRead    Scope = "secrets:read"
	SecretsWrite   Scope = "secrets:write"
	SchedulesRead  Scope = "schedules:read"
	SchedulesWrite Scope = "schedules:write"
	ChannelsRead   Scope = "channels:read"
	ChannelsWrite  Scope = "channels:write"
	RunsRead       Scope = "runs:read"
	RunsStart      Scope = "runs:start"
	JobsExecute    Scope = "jobs:execute" // только ключ агента, человеку не нужно

	// Эти права ключу выдать нельзя.
	TelemetryWrite Scope = "telemetry:write" // только токен запуска
	Internal       Scope = "internal"        // только сервисы
	Public         Scope = "public"          // проверка не нужна
)

var Grantable = []Scope{
	AccountRead, KeysRead, KeysWrite, ProjectsRead, ProjectsWrite,
	ScenariosRead, ScenariosWrite, SecretsRead, SecretsWrite,
	SchedulesRead, SchedulesWrite, ChannelsRead, ChannelsWrite,
	RunsRead, RunsStart, JobsExecute,
}

func ParseScopes(raw []string) ([]Scope, error) {
	scopes := make([]Scope, len(raw))
	for i, s := range raw {
		if !slices.Contains(Grantable, Scope(s)) {
			return nil, fmt.Errorf("unknown scope %q: %w", s, errs.Invalid)
		}
		scopes[i] = Scope(s)
	}
	return scopes, nil
}

// serviceScopes это всё, что сервисы делают друг у друга. Сервисный токен не
// открывает остальных методов: ошибка в одном сервисе не должна давать власть
// над всей платформой.
var serviceScopes = []Scope{Internal, ScenariosRead}

func known(s Scope) bool {
	return s == TelemetryWrite || s == Internal || s == Public || slices.Contains(Grantable, s)
}
