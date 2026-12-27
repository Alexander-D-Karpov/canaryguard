// Package auth проверяет право на метод из proto. Доступ к конкретному проекту проверяет обработчик.
package auth

import (
	"context"
	"fmt"
	"slices"

	"go.akarpov.ru/canaryguard/common/errs"
)

type Kind string

const (
	User    Kind = "user"    // вошёл через интерфейс
	Key     Kind = "key"     // API-ключ, в том числе у агента
	Run     Kind = "run"     // токен одного запуска
	Service Kind = "service" // другой сервис платформы
)

type Principal struct {
	Kind   Kind    `json:"kind"`
	ID     string  `json:"id"`
	Name   string  `json:"name,omitempty"`
	Scopes []Scope `json:"scopes,omitempty"`
	// Пустой список значит «любой». У человека и сервиса он всегда пуст.
	Projects []string `json:"projects,omitempty"`
	Pools    []string `json:"pools,omitempty"`
	// Заполнено только при Kind == Run.
	RunID      string `json:"run,omitempty"`
	ScenarioID string `json:"scenario,omitempty"`
}

func ForRun(runID, projectID, scenarioID string) Principal {
	return Principal{
		Kind: Run, ID: runID, RunID: runID, ScenarioID: scenarioID,
		Projects: []string{projectID}, Scopes: []Scope{TelemetryWrite},
	}
}

// Can сообщает, есть ли право. Важен и вид вызывающего: задания берёт только
// ключ, события пишет только запуск.
func (p Principal) Can(s Scope) bool {
	switch p.Kind {
	case Service:
		return slices.Contains(serviceScopes, s)
	case User:
		return s != JobsExecute && slices.Contains(Grantable, s)
	case Key:
		return slices.Contains(Grantable, s) && slices.Contains(p.Scopes, s)
	case Run:
		return s == TelemetryWrite && p.RunID != "" && len(p.Projects) == 1
	default:
		return false
	}
}

// CheckProject возвращает errs.NotFound, если проект недоступен: чужому ключу
// незачем знать, что такой проект есть.
func (p Principal) CheckProject(id string) error {
	if len(p.Projects) == 0 || slices.Contains(p.Projects, id) {
		return nil
	}
	return fmt.Errorf("project %s: %w", id, errs.NotFound)
}

func (p Principal) CheckPool(name string) error {
	if len(p.Pools) == 0 || slices.Contains(p.Pools, name) {
		return nil
	}
	return fmt.Errorf("pool %s: %w", name, errs.Denied)
}

type contextKey struct{}

func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// From достаёт вызывающего. Без проверки входа вернёт пустого, у которого нет
// ни одного права.
func From(ctx context.Context) Principal {
	p, _ := ctx.Value(contextKey{}).(Principal)
	return p
}
