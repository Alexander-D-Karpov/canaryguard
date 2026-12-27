package auth

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/errs"
)

const KeyPrefix = "cg_"

// keyCacheTTL это и предел, в течение которого отозванный ключ ещё работает.
const keyCacheTTL = 30 * time.Second

// KeyVerifier узнаёт владельца API-ключа. У control это его собственная база,
// у остальных RemoteKeys.
type KeyVerifier interface {
	VerifyKey(ctx context.Context, secret string) (Principal, error)
}

type RemoteKeys struct {
	client canaryguardv1connect.AuthServiceClient

	mu    sync.Mutex
	cache map[[sha256.Size]byte]cachedKey
}

type cachedKey struct {
	principal Principal
	until     time.Time
}

// NewRemoteKeys принимает клиент, собранный через rpc.Internal.
func NewRemoteKeys(control *connect.Client) *RemoteKeys {
	return &RemoteKeys{
		client: canaryguardv1connect.NewAuthServiceClient(control),
		cache:  make(map[[sha256.Size]byte]cachedKey),
	}
}

func (k *RemoteKeys) VerifyKey(ctx context.Context, secret string) (Principal, error) {
	sum := sha256.Sum256([]byte(secret))
	now := time.Now()

	k.mu.Lock()
	hit, ok := k.cache[sum]
	k.mu.Unlock()
	if ok && now.Before(hit.until) {
		return hit.principal, nil
	}

	resp, err := k.client.VerifyKey(ctx, &v1.VerifyKeyRequest{Secret: secret})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnauthenticated {
			return Principal{}, fmt.Errorf("api key is not valid: %w", errs.Unauthenticated)
		}
		return Principal{}, fmt.Errorf("verify api key: %w", err)
	}
	p := principalFromKey(resp)
	until := now.Add(keyCacheTTL)
	if exp := resp.GetExpiresAt(); exp != nil && exp.AsTime().Before(until) {
		until = exp.AsTime()
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	for old, c := range k.cache {
		if now.After(c.until) {
			delete(k.cache, old)
		}
	}
	k.cache[sum] = cachedKey{p, until}
	return p, nil
}

func principalFromKey(resp *v1.VerifyKeyResponse) Principal {
	grant := resp.GetGrant()
	p := Principal{
		Kind: Key, ID: resp.GetKeyId(), Name: resp.GetName(),
		Projects: grant.GetProjectIds(), Pools: grant.GetPools(),
	}
	for _, s := range grant.GetScopes() {
		p.Scopes = append(p.Scopes, Scope(s))
	}
	return p
}
