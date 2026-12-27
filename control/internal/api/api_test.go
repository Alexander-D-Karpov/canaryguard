package api_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/pg/pgtest"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.akarpov.ru/canaryguard/common/seal"
	"go.akarpov.ru/canaryguard/control/internal/account"
	"go.akarpov.ru/canaryguard/control/internal/api"
	"go.akarpov.ru/canaryguard/control/internal/key"
	"go.akarpov.ru/canaryguard/control/internal/project"
	"go.akarpov.ru/canaryguard/control/internal/scenario"
	"go.akarpov.ru/canaryguard/control/internal/secret"
	"go.akarpov.ru/canaryguard/control/migrations"
)

type fixture struct {
	*rpctest.Server
	db       *pgxpool.Pool
	accounts *account.Store
}

func start(t *testing.T) *fixture {
	t.Helper()
	db := pgtest.New(t, migrations.FS)
	sealKey, err := seal.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	keys, secrets, accounts := key.NewStore(db), secret.NewStore(db, sealKey), account.NewStore(db)
	if err := accounts.Ensure(t.Context(), "Admin", "s3cret"); err != nil {
		t.Fatal(err)
	}
	handler := &api.Auth{Accounts: accounts, Keys: keys}
	srv := rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterAuthServiceHandler(s, handler)
		canaryguardv1connect.RegisterKeyServiceHandler(s, &api.Keys{Store: keys})
		canaryguardv1connect.RegisterProjectServiceHandler(s, &api.Projects{Store: project.NewStore(db)})
		canaryguardv1connect.RegisterScenarioServiceHandler(s, &api.Scenarios{Store: scenario.NewStore(db, secrets)})
		canaryguardv1connect.RegisterSecretServiceHandler(s, &api.Secrets{Store: secrets})
	}, rpctest.WithKeys(keys))
	handler.Signer = srv.Signer
	return &fixture{srv, db, accounts}
}

func (f *fixture) project(t *testing.T, name string) string {
	t.Helper()
	resp, err := canaryguardv1connect.NewProjectServiceClient(f.As(rpctest.User)).
		CreateProject(t.Context(), &v1.CreateProjectRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetProject().GetId()
}

func (f *fixture) createKey(t *testing.T, as *connect.Client, g *v1.Grant, expires *timestamppb.Timestamp) (*v1.ApiKey, string, error) {
	t.Helper()
	resp, err := canaryguardv1connect.NewKeyServiceClient(as).
		CreateKey(t.Context(), &v1.CreateKeyRequest{Name: "k", Grant: g, ExpiresAt: expires})
	return resp.GetKey(), resp.GetSecret(), err
}

func (f *fixture) mustKey(t *testing.T, as *connect.Client, g *v1.Grant) (*v1.ApiKey, *connect.Client) {
	t.Helper()
	k, secret, err := f.createKey(t, as, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	return k, f.With(secret)
}

func projects(t *testing.T, c *connect.Client) ([]string, error) {
	t.Helper()
	resp, err := canaryguardv1connect.NewProjectServiceClient(c).ListProjects(t.Context(), &v1.ListProjectsRequest{})
	var names []string
	for _, p := range resp.GetProjects() {
		names = append(names, p.GetName())
	}
	return names, err
}

func TestSession(t *testing.T) {
	f := start(t)
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	call := func(method, body string) (int, string, http.Header) {
		t.Helper()
		resp, err := browser.Post(f.URL+"/canaryguard.v1.AuthService/"+method, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text), resp.Header
	}
	if code, _, _ := call("GetMe", "{}"); code != http.StatusUnauthorized {
		t.Fatalf("before login: %d", code)
	}
	code, body, header := call("Login", `{"login":" ADMIN ","password":"s3cret"}`)
	cookie := header.Get("Set-Cookie")
	if code != http.StatusOK || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Strict") {
		t.Fatalf("login: %d %s, cookie %q", code, body, cookie)
	}
	if strings.Contains(body, "eyJ") {
		t.Fatalf("token leaked into the body: %s", body)
	}
	if code, body, _ := call("GetMe", "{}"); code != http.StatusOK || !strings.Contains(body, `"login":"admin"`) {
		t.Fatalf("after login: %d %s", code, body)
	}
	call("Logout", "{}")
	if code, _, _ := call("GetMe", "{}"); code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", code)
	}
}

func TestLoginRejects(t *testing.T) {
	f := start(t)
	client := canaryguardv1connect.NewAuthServiceClient(f.With("none"))
	login := func(login, password string) error {
		_, err := client.Login(t.Context(), &v1.LoginRequest{Login: login, Password: password})
		return err
	}
	unknown, wrong := login("nobody", "x"), login("admin", "x")
	rpctest.WantCode(t, unknown, connect.CodeUnauthenticated)
	if unknown.Error() != wrong.Error() {
		t.Fatalf("answers differ: %q and %q", unknown, wrong)
	}
	for range 4 {
		rpctest.WantCode(t, login("admin", "x"), connect.CodeUnauthenticated)
	}
	rpctest.WantCode(t, login("admin", "s3cret"), connect.CodeResourceExhausted)
}

func TestPasswordFollowsConfig(t *testing.T) {
	f := start(t)
	if err := f.accounts.Ensure(t.Context(), "admin", "changed"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.accounts.Login(t.Context(), "admin", "s3cret"); err == nil {
		t.Fatal("old password still works")
	}
	if _, err := f.accounts.Login(t.Context(), "admin", "changed"); err != nil {
		t.Fatal(err)
	}
}

func TestKeyLifecycle(t *testing.T) {
	f := start(t)
	user := f.As(rpctest.User)
	k, secret, err := f.createKey(t, user, &v1.Grant{Scopes: []string{"projects:read", "keys:write"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, k.GetPrefix()+"_") {
		t.Fatalf("secret %q does not start with %q", secret, k.GetPrefix())
	}
	if _, err := projects(t, f.With(secret)); err != nil {
		t.Fatal(err)
	}
	last := secret[len(secret)-1]
	swapped := secret[:len(secret)-1] + string(map[bool]byte{true: 'B', false: 'A'}[last == 'A'])
	_, err = projects(t, f.With(swapped))
	rpctest.WantCode(t, err, connect.CodeUnauthenticated)

	var leaked int
	if err := f.db.QueryRow(t.Context(), "SELECT count(*) FROM api_keys k WHERE k::text LIKE '%' || $1 || '%'", secret).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("full key is stored: %d, %v", leaked, err)
	}

	_, child := f.mustKey(t, f.With(secret), &v1.Grant{Scopes: []string{"projects:read"}})
	if _, err := projects(t, child); err != nil {
		t.Fatal(err)
	}
	if _, err := canaryguardv1connect.NewKeyServiceClient(user).RevokeKey(t.Context(), &v1.RevokeKeyRequest{Id: k.GetId()}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*connect.Client{f.With(secret), child} {
		_, err := projects(t, c)
		rpctest.WantCode(t, err, connect.CodeUnauthenticated)
	}
	_, err = canaryguardv1connect.NewKeyServiceClient(user).RevokeKey(t.Context(), &v1.RevokeKeyRequest{Id: k.GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
}

func TestExpiredKey(t *testing.T) {
	f := start(t)
	k, secret, err := f.createKey(t, f.As(rpctest.User), &v1.Grant{Scopes: []string{"projects:read"}}, timestamppb.New(time.Now().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(t.Context(), "UPDATE api_keys SET expires_at = now() - interval '1 second' WHERE id = $1", k.GetId()); err != nil {
		t.Fatal(err)
	}
	_, err = projects(t, f.With(secret))
	rpctest.WantCode(t, err, connect.CodeUnauthenticated)
	_, _, err = f.createKey(t, f.As(rpctest.User), &v1.Grant{Scopes: []string{"projects:read"}}, timestamppb.New(time.Now().Add(-time.Hour)))
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}

// Ключ с правом создавать ключи не может выдать больше, чем есть у него самого.
func TestDelegation(t *testing.T) {
	f := start(t)
	a, b := f.project(t, "A"), f.project(t, "B")
	expires := timestamppb.New(time.Now().Add(24 * time.Hour))
	_, secret, err := f.createKey(t, f.As(rpctest.User), &v1.Grant{
		Scopes: []string{"keys:write", "keys:read", "runs:read"}, ProjectIds: []string{a}, Pools: []string{"fog"},
	}, expires)
	if err != nil {
		t.Fatal(err)
	}
	parent := f.With(secret)
	ok := func() *v1.Grant {
		return &v1.Grant{Scopes: []string{"runs:read"}, ProjectIds: []string{a}, Pools: []string{"fog"}}
	}
	if _, _, err := f.createKey(t, parent, ok(), expires); err != nil {
		t.Fatalf("same grant: %v", err)
	}
	for name, change := range map[string]func(*v1.Grant) *timestamppb.Timestamp{
		"scope it lacks": func(g *v1.Grant) *timestamppb.Timestamp { g.Scopes = []string{"runs:start"}; return expires },
		"other project":  func(g *v1.Grant) *timestamppb.Timestamp { g.ProjectIds = []string{b}; return expires },
		"any project":    func(g *v1.Grant) *timestamppb.Timestamp { g.ProjectIds = nil; return expires },
		"other pool":     func(g *v1.Grant) *timestamppb.Timestamp { g.Pools = []string{"cloud"}; return expires },
		"any pool":       func(g *v1.Grant) *timestamppb.Timestamp { g.Pools = nil; return expires },
		"longer life":    func(*v1.Grant) *timestamppb.Timestamp { return timestamppb.New(expires.AsTime().Add(time.Second)) },
		"no expiry":      func(*v1.Grant) *timestamppb.Timestamp { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			g := ok()
			_, _, err := f.createKey(t, parent, g, change(g))
			rpctest.WantCode(t, err, connect.CodePermissionDenied)
		})
	}
	// Права, которых ключу не бывает, не выдаст и человек.
	_, _, err = f.createKey(t, f.As(rpctest.User), &v1.Grant{Scopes: []string{"internal"}}, nil)
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
	_, _, err = f.createKey(t, f.As(rpctest.User), &v1.Grant{Scopes: []string{"runs:read"}, ProjectIds: []string{"01900000-0000-7000-8000-000000000000"}}, nil)
	rpctest.WantCode(t, err, connect.CodeNotFound)
}

func TestKeyOfDeletedProjectSeesNothing(t *testing.T) {
	f := start(t)
	a := f.project(t, "A")
	f.project(t, "B")
	_, reader := f.mustKey(t, f.As(rpctest.User), &v1.Grant{Scopes: []string{"projects:read"}, ProjectIds: []string{a}})
	if names, err := projects(t, reader); err != nil || !slices.Equal(names, []string{"A"}) {
		t.Fatalf("%v, %v", names, err)
	}
	if _, err := canaryguardv1connect.NewProjectServiceClient(f.As(rpctest.User)).DeleteProject(t.Context(), &v1.DeleteProjectRequest{Id: a}); err != nil {
		t.Fatal(err)
	}
	if names, err := projects(t, reader); err != nil || len(names) != 0 {
		t.Fatalf("key of a deleted project sees %v, %v", names, err)
	}
}

func TestLimitedKeySeesOnlyItsProjects(t *testing.T) {
	f := start(t)
	a, b := f.project(t, "A"), f.project(t, "B")
	user := f.As(rpctest.User)
	f.mustKey(t, user, &v1.Grant{Scopes: []string{"runs:read"}})
	f.mustKey(t, user, &v1.Grant{Scopes: []string{"runs:read"}, ProjectIds: []string{b}})
	_, limited := f.mustKey(t, user, &v1.Grant{
		Scopes: []string{"projects:read", "projects:write", "scenarios:read", "scenarios:write", "keys:read", "secrets:write"}, ProjectIds: []string{a},
	})
	p := canaryguardv1connect.NewProjectServiceClient(limited)
	_, err := p.GetProject(t.Context(), &v1.GetProjectRequest{Id: b})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = p.CreateProject(t.Context(), &v1.CreateProjectRequest{Name: "C"})
	rpctest.WantCode(t, err, connect.CodePermissionDenied)
	_, err = p.GetProject(t.Context(), &v1.GetProjectRequest{Id: "not-a-uuid"})
	rpctest.WantCode(t, err, connect.CodeNotFound)

	sc, err := canaryguardv1connect.NewScenarioServiceClient(user).CreateScenario(t.Context(), &v1.CreateScenarioRequest{ProjectId: b, Name: "s", Spec: &v1.ScenarioSpec{Image: "alpine"}})
	if err != nil {
		t.Fatal(err)
	}
	s := canaryguardv1connect.NewScenarioServiceClient(limited)
	_, err = s.GetScenario(t.Context(), &v1.GetScenarioRequest{Id: sc.GetScenario().GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = s.DeleteScenario(t.Context(), &v1.DeleteScenarioRequest{Id: sc.GetScenario().GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = canaryguardv1connect.NewSecretServiceClient(limited).PutSecret(t.Context(), &v1.PutSecretRequest{ProjectId: b, Name: "X", Value: "1"})
	rpctest.WantCode(t, err, connect.CodeNotFound)

	keys, err := canaryguardv1connect.NewKeyServiceClient(limited).ListKeys(t.Context(), &v1.ListKeysRequest{})
	if err != nil || len(keys.GetKeys()) != 1 {
		t.Fatalf("limited key sees %d keys, %v", len(keys.GetKeys()), err)
	}
}

func TestScenarioDefaultsAndLimits(t *testing.T) {
	f := start(t)
	pid := f.project(t, "A")
	client := canaryguardv1connect.NewScenarioServiceClient(f.As(rpctest.User))
	n := 0
	create := func(spec *v1.ScenarioSpec) (*v1.ScenarioSpec, error) {
		n++
		resp, err := client.CreateScenario(t.Context(), &v1.CreateScenarioRequest{ProjectId: pid, Name: fmt.Sprint("s", n), Spec: spec})
		return resp.GetScenario().GetSpec(), err
	}
	got, err := create(&v1.ScenarioSpec{Image: "alpine:3"})
	if err != nil {
		t.Fatal(err)
	}
	if l := got.GetLimits(); l.GetCpuMillis() != 500 || l.GetMemoryMb() != 256 || l.GetPids() != 128 ||
		got.GetTimeout().AsDuration() != 2*time.Minute || got.GetSilenceTimeout().AsDuration() != time.Minute {
		t.Fatalf("defaults: %v", got)
	}
	got, err = create(&v1.ScenarioSpec{Image: "alpine", Timeout: durationpb.New(5 * time.Second)})
	if err != nil || got.GetSilenceTimeout().AsDuration() != 5*time.Second {
		t.Fatalf("short timeout: %v, %v", got, err)
	}
	limits := func(cpu, memory, pids int32) *v1.ScenarioSpec {
		return &v1.ScenarioSpec{Image: "alpine", Limits: &v1.Limits{CpuMillis: cpu, MemoryMb: memory, Pids: pids}}
	}
	timeouts := func(timeout, silence time.Duration) *v1.ScenarioSpec {
		return &v1.ScenarioSpec{Image: "alpine", Timeout: durationpb.New(timeout), SilenceTimeout: durationpb.New(silence)}
	}
	env := func(k, v string) *v1.ScenarioSpec {
		return &v1.ScenarioSpec{Image: "alpine", Env: map[string]string{k: v}}
	}
	for name, spec := range map[string]*v1.ScenarioSpec{
		"lowest": limits(100, 64, 16), "highest": limits(4000, 4096, 1024),
		"longest": timeouts(30*time.Minute, 30*time.Minute), "shortest": timeouts(5*time.Second, 5*time.Second),
		"registry": {Image: "ghcr.io/shop/canary@sha256:" + strings.Repeat("a", 64)}, "secret": env("PASSWORD", "x${secret:MISSING}y"),
	} {
		if _, err := create(spec); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, spec := range map[string]*v1.ScenarioSpec{
		"no image": {}, "bad image": {Image: "Bad Image"},
		"cpu low": limits(99, 0, 0), "cpu high": limits(4001, 0, 0), "memory low": limits(0, 63, 0), "memory high": limits(0, 4097, 0),
		"pids low": limits(0, 0, 15), "pids high": limits(0, 0, 1025), "negative": limits(-1, 0, 0),
		"timeout low": timeouts(4*time.Second, 0), "timeout high": timeouts(30*time.Minute+1, 0), "silence over timeout": timeouts(time.Minute, time.Minute+1),
		"env name": env("A-B", ""), "env reserved": env("CANARY_TOKEN", "x"), "env secret name": env("A", "${secret:lower}"), "env unclosed": env("A", "${secret:X"),
		"env size": env("A", strings.Repeat("x", 64<<10)),
	} {
		_, err := create(spec)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
	if _, err := create(limits(0, 8, 0)); !strings.Contains(err.Error(), "memory_mb is 8, want 64 to 4096") {
		t.Errorf("message: %v", err)
	}
	_, err = client.CreateScenario(t.Context(), &v1.CreateScenarioRequest{ProjectId: pid, Name: "s1", Spec: &v1.ScenarioSpec{Image: "alpine"}})
	rpctest.WantCode(t, err, connect.CodeAlreadyExists)
}

func TestSecrets(t *testing.T) {
	f := start(t)
	a, b := f.project(t, "A"), f.project(t, "B")
	user := f.As(rpctest.User)
	secrets := canaryguardv1connect.NewSecretServiceClient(user)
	put := func(project, name, value string) error {
		_, err := secrets.PutSecret(t.Context(), &v1.PutSecretRequest{ProjectId: project, Name: name, Value: value})
		return err
	}
	for name, err := range map[string]error{"one": put(a, "USER", "sasha"), "two": put(a, "PASS", "p$ss"), "other": put(b, "PASS", "other")} {
		if err != nil {
			t.Fatal(name, err)
		}
	}
	rpctest.WantCode(t, put(a, "lower", "x"), connect.CodeInvalidArgument)
	rpctest.WantCode(t, put(a, "EMPTY", ""), connect.CodeInvalidArgument)
	rpctest.WantCode(t, put(a, "BIG", strings.Repeat("x", 32<<10+1)), connect.CodeInvalidArgument)

	scenarios := canaryguardv1connect.NewScenarioServiceClient(user)
	created, err := scenarios.CreateScenario(t.Context(), &v1.CreateScenarioRequest{ProjectId: a, Name: "s", Spec: &v1.ScenarioSpec{
		Image: "alpine", Env: map[string]string{"DSN": "http://${secret:USER}:${secret:PASS}@shop", "RAW": "$${secret:USER}", "PLAIN": "$HOME"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sid := created.GetScenario().GetId()
	seen, err := scenarios.GetScenario(t.Context(), &v1.GetScenarioRequest{Id: sid})
	if err != nil || strings.Contains(seen.String(), "p$ss") {
		t.Fatalf("secret is visible: %v, %v", seen, err)
	}
	resolve := func(c *connect.Client) (map[string]string, error) {
		resp, err := canaryguardv1connect.NewScenarioServiceClient(c).ResolveScenario(t.Context(), &v1.ResolveScenarioRequest{Id: sid})
		return resp.GetScenario().GetSpec().GetEnv(), err
	}
	_, err = resolve(user)
	rpctest.WantCode(t, err, connect.CodePermissionDenied)
	env, err := resolve(f.Service())
	if err != nil {
		t.Fatal(err)
	}
	if env["DSN"] != "http://sasha:p$ss@shop" || env["RAW"] != "${secret:USER}" || env["PLAIN"] != "$HOME" {
		t.Fatalf("env %v", env)
	}

	// Секрет вырос после сохранения сценария.
	if err := put(a, "USER", strings.Repeat("x", 32<<10)); err != nil {
		t.Fatal(err)
	}
	if err := put(a, "PASS", strings.Repeat("x", 32<<10)); err != nil {
		t.Fatal(err)
	}
	_, err = resolve(f.Service())
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)

	if _, err := f.db.Exec(t.Context(), `UPDATE secrets SET sealed = (SELECT sealed FROM secrets WHERE project_id = $2 AND name = 'PASS')
		WHERE project_id = $1 AND name = 'PASS'`, a, b); err != nil {
		t.Fatal(err)
	}
	_, err = resolve(f.Service())
	rpctest.WantCode(t, err, connect.CodeInternal)

	if _, err := secrets.DeleteSecret(t.Context(), &v1.DeleteSecretRequest{ProjectId: a, Name: "PASS"}); err != nil {
		t.Fatal(err)
	}
	_, err = resolve(f.Service())
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "secret PASS is not set") {
		t.Fatalf("message: %v", err)
	}
	list, err := secrets.ListSecrets(t.Context(), &v1.ListSecretsRequest{ProjectId: a})
	if err != nil || len(list.GetSecrets()) != 1 {
		t.Fatalf("%v, %v", list, err)
	}
}

func TestDeleteProjectTakesScenarios(t *testing.T) {
	f := start(t)
	pid := f.project(t, "A")
	user := f.As(rpctest.User)
	scenarios := canaryguardv1connect.NewScenarioServiceClient(user)
	sc, err := scenarios.CreateScenario(t.Context(), &v1.CreateScenarioRequest{ProjectId: pid, Name: "s", Spec: &v1.ScenarioSpec{Image: "alpine"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := canaryguardv1connect.NewProjectServiceClient(user).DeleteProject(t.Context(), &v1.DeleteProjectRequest{Id: pid}); err != nil {
		t.Fatal(err)
	}
	_, err = canaryguardv1connect.NewScenarioServiceClient(f.Service()).ResolveScenario(t.Context(), &v1.ResolveScenarioRequest{Id: sc.GetScenario().GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
}
