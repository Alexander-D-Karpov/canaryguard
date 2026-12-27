package stand

import (
	"context"
	"strings"
	"time"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
)

const demoProject = "Demo"

// AgentKey возвращает новый ключ для агента этой машины или пустую строку, если
// прежний ещё годится. Заодно заводит проект Demo.
func AgentKey(ctx context.Context, c *Client, current, pool string) (string, error) {
	if _, err := c.Project(ctx, demoProject, "The test shop that comes with CanaryGuard"); err != nil {
		return "", err
	}
	const name = "This machine"
	return c.renew(ctx, current, name, &v1.Grant{Scopes: []string{string(auth.JobsExecute)}, Pools: []string{pool}})
}

func LoadKey(ctx context.Context, c *Client) (string, error) {
	return c.renew(ctx, "", "Load test", &v1.Grant{Scopes: []string{string(auth.ProjectsRead), string(auth.RunsRead)}})
}

// renew выпускает ключ, если прежнего нет или его отозвали. Ключи с тем же
// именем, которые уже никому не известны, отзывает, чтобы они не копились.
func (c *Client) renew(ctx context.Context, current, name string, grant *v1.Grant) (string, error) {
	list, err := c.Keys.ListKeys(ctx, &v1.ListKeysRequest{})
	if err != nil {
		return "", err
	}
	var stale []string
	for _, k := range list.GetKeys() {
		if k.GetName() != name {
			continue
		}
		expired := k.GetExpiresAt() != nil && k.GetExpiresAt().AsTime().Before(time.Now())
		if current != "" && strings.HasPrefix(current, k.GetPrefix()) && !expired {
			return "", nil
		}
		stale = append(stale, k.GetId())
	}
	made, err := c.Keys.CreateKey(ctx, &v1.CreateKeyRequest{Name: name, Grant: grant})
	if err != nil {
		return "", err
	}
	for _, id := range stale {
		if _, err := c.Keys.RevokeKey(ctx, &v1.RevokeKeyRequest{Id: id}); err != nil {
			return "", err
		}
	}
	return made.GetSecret(), nil
}
