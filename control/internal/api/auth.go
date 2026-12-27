package api

import (
	"context"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/control/internal/account"
	"go.akarpov.ru/canaryguard/control/internal/key"
)

const sessionTTL = 12 * time.Hour

type Auth struct {
	Accounts     *account.Store
	Keys         *key.Store
	Signer       *auth.Signer
	SecureCookie bool
}

// Login проверяет пароль и ставит cookie. Токен отдаём только в ней: странице
// он не нужен, а украсть его скриптом нельзя.
func (a *Auth) Login(ctx context.Context, req *v1.LoginRequest) (*v1.LoginResponse, error) {
	u, err := a.Accounts.Login(ctx, req.GetLogin(), req.GetPassword())
	if err != nil {
		return nil, err
	}
	token, err := a.Signer.Sign(auth.Principal{Kind: auth.User, ID: u.ID, Name: u.Login}, sessionTTL)
	if err != nil {
		return nil, err
	}
	a.setCookie(ctx, token, int(sessionTTL.Seconds()))
	return &v1.LoginResponse{User: &v1.User{Id: u.ID, Login: u.Login}}, nil
}

// Logout убирает cookie. Уже выпущенный токен действует до конца срока.
func (a *Auth) Logout(ctx context.Context, _ *v1.LogoutRequest) (*v1.LogoutResponse, error) {
	a.setCookie(ctx, "", -1)
	return &v1.LogoutResponse{}, nil
}

func (a *Auth) setCookie(ctx context.Context, value string, maxAge int) {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return
	}
	info.ResponseHeader().Add("Set-Cookie", (&http.Cookie{
		Name: auth.SessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.SecureCookie, SameSite: http.SameSiteStrictMode,
	}).String())
}

func (a *Auth) GetMe(ctx context.Context, _ *v1.GetMeRequest) (*v1.GetMeResponse, error) {
	p := auth.From(ctx)
	return &v1.GetMeResponse{User: &v1.User{Id: p.ID, Login: p.Name}}, nil
}

func (a *Auth) VerifyKey(ctx context.Context, req *v1.VerifyKeyRequest) (*v1.VerifyKeyResponse, error) {
	k, err := a.Keys.Verify(ctx, req.GetSecret())
	if err != nil {
		return nil, err
	}
	return &v1.VerifyKeyResponse{KeyId: k.ID, Name: k.Name, Grant: grantToProto(k.Grant), ExpiresAt: timeToProto(k.ExpiresAt)}, nil
}

type Keys struct{ Store *key.Store }

// CreateKey выпускает ключ не сильнее того, кто его создаёт.
func (s *Keys) CreateKey(ctx context.Context, req *v1.CreateKeyRequest) (*v1.CreateKeyResponse, error) {
	scopes, err := auth.ParseScopes(req.GetGrant().GetScopes())
	if err != nil {
		return nil, err
	}
	var expires *time.Time
	if t := req.GetExpiresAt(); t != nil {
		if t.CheckValid() != nil {
			return nil, errs.Invalid
		}
		expires = new(t.AsTime())
	}
	k, secret, err := s.Store.Create(ctx, auth.From(ctx), req.GetName(), key.Grant{
		Scopes: scopes, Projects: req.GetGrant().GetProjectIds(), Pools: req.GetGrant().GetPools(),
	}, expires)
	if err != nil {
		return nil, err
	}
	return &v1.CreateKeyResponse{Key: keyToProto(k), Secret: secret}, nil
}

func (s *Keys) ListKeys(ctx context.Context, _ *v1.ListKeysRequest) (*v1.ListKeysResponse, error) {
	keys, err := s.Store.List(ctx, auth.From(ctx))
	if err != nil {
		return nil, err
	}
	out := &v1.ListKeysResponse{Keys: make([]*v1.ApiKey, len(keys))}
	for i, k := range keys {
		out.Keys[i] = keyToProto(k)
	}
	return out, nil
}

// RevokeKey отзывает ключ вместе с потомками.
func (s *Keys) RevokeKey(ctx context.Context, req *v1.RevokeKeyRequest) (*v1.RevokeKeyResponse, error) {
	if err := s.Store.Revoke(ctx, auth.From(ctx), req.GetId()); err != nil {
		return nil, err
	}
	return &v1.RevokeKeyResponse{}, nil
}

func keyToProto(k key.Key) *v1.ApiKey {
	return &v1.ApiKey{
		Id: k.ID, Name: k.Name, Grant: grantToProto(k.Grant), Prefix: k.Prefix(),
		CreatedAt: timestamppb.New(k.CreatedAt), ExpiresAt: timeToProto(k.ExpiresAt), LastUsedAt: timeToProto(k.LastUsedAt),
	}
}

func grantToProto(g key.Grant) *v1.Grant {
	out := &v1.Grant{ProjectIds: g.Projects, Pools: g.Pools}
	for _, s := range g.Scopes {
		out.Scopes = append(out.Scopes, string(s))
	}
	return out
}

func timeToProto(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}
