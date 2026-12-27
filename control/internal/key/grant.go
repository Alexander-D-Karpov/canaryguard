package key

import (
	"fmt"
	"slices"
	"time"

	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
)

// Пустой список проектов или пулов не ограничивает доступ.
type Grant struct {
	Scopes   []auth.Scope
	Projects []string
	Pools    []string
}

func checkDelegation(creator auth.Principal, creatorExpires *time.Time, g Grant, expires *time.Time) error {
	if creator.Kind == auth.User {
		return nil
	}
	for _, s := range g.Scopes {
		if !creator.Can(s) {
			return fmt.Errorf("you cannot grant %s because you do not have it: %w", s, errs.Denied)
		}
	}
	if err := within("project", creator.Projects, g.Projects); err != nil {
		return err
	}
	if err := within("pool", creator.Pools, g.Pools); err != nil {
		return err
	}
	if creatorExpires != nil && (expires == nil || expires.After(*creatorExpires)) {
		return fmt.Errorf("the key must expire no later than %s, like the one that creates it: %w",
			creatorExpires.UTC().Format(time.RFC3339), errs.Denied)
	}
	return nil
}

// within требует, чтобы want был подмножеством own. Пустой own это «любой», а
// пустой want при непустом own это попытка получить «любой».
func within(what string, own, want []string) error {
	if len(own) == 0 {
		return nil
	}
	if len(want) == 0 {
		return fmt.Errorf("you cannot grant every %s, name the ones you have: %w", what, errs.Denied)
	}
	for _, w := range want {
		if !slices.Contains(own, w) {
			return fmt.Errorf("you cannot grant %s %s: %w", what, w, errs.Denied)
		}
	}
	return nil
}
