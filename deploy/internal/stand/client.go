package stand

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2/connecthttp"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/rpc"
)

type Client struct {
	URL        string
	Credential string

	Projects  canaryguardv1connect.ProjectServiceClient
	Scenarios canaryguardv1connect.ScenarioServiceClient
	Secrets   canaryguardv1connect.SecretServiceClient
	Keys      canaryguardv1connect.KeyServiceClient
	Schedules canaryguardv1connect.ScheduleServiceClient
	Runs      canaryguardv1connect.RunServiceClient
	Agents    canaryguardv1connect.AgentServiceClient
	History   canaryguardv1connect.HistoryServiceClient
	Channels  canaryguardv1connect.ChannelServiceClient
	Telemetry canaryguardv1connect.TelemetryServiceClient
}

func As(url, credential string) *Client {
	url = strings.TrimRight(url, "/")
	c := rpc.External(http.DefaultClient, url, credential, connecthttp.WithWebSocket())
	return &Client{
		URL: url, Credential: credential,
		Projects: canaryguardv1connect.NewProjectServiceClient(c), Scenarios: canaryguardv1connect.NewScenarioServiceClient(c),
		Secrets: canaryguardv1connect.NewSecretServiceClient(c), Keys: canaryguardv1connect.NewKeyServiceClient(c),
		Schedules: canaryguardv1connect.NewScheduleServiceClient(c), Runs: canaryguardv1connect.NewRunServiceClient(c),
		Agents: canaryguardv1connect.NewAgentServiceClient(c), History: canaryguardv1connect.NewHistoryServiceClient(c),
		Channels: canaryguardv1connect.NewChannelServiceClient(c), Telemetry: canaryguardv1connect.NewTelemetryServiceClient(c),
	}
}

// Login входит как человек. Платформа могла ещё не подняться, поэтому ждёт её до
// минуты.
func Login(ctx context.Context, url, login, password string) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	pause := backoff.Backoff{Min: 300 * time.Millisecond, Max: 3 * time.Second}
	for {
		token, err := session(ctx, strings.TrimRight(url, "/"), login, password)
		if err == nil {
			return As(url, token), nil
		}
		if errors.Is(err, errRefused) || pause.Wait(ctx) != nil {
			return nil, fmt.Errorf("sign in to %s: %w", url, err)
		}
	}
}

var errRefused = errors.New("login or password does not fit")

func session(ctx context.Context, url, login, password string) (string, error) {
	body, _ := json.Marshal(map[string]string{"login": login, "password": password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/canaryguard.v1.AuthService/Login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", errRefused
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			return c.Value, nil
		}
	}
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	return "", fmt.Errorf("%s: %s", resp.Status, answer)
}

func (c *Client) Watch(ctx context.Context, run string, after int64, take func(*v1.WatchRunResponse) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.History.WatchRun(ctx)
	if err != nil {
		return err
	}
	if err := errors.Join(stream.Send(&v1.WatchRunRequest{RunId: run, After: after}), stream.CloseSend()); err != nil {
		return err
	}
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		if !take(msg) {
			return nil
		}
	}
}

func (c *Client) Project(ctx context.Context, name, description string) (*v1.Project, error) {
	list, err := c.Projects.ListProjects(ctx, &v1.ListProjectsRequest{})
	if err != nil {
		return nil, err
	}
	for _, p := range list.GetProjects() {
		if p.GetName() == name {
			return p, nil
		}
	}
	made, err := c.Projects.CreateProject(ctx, &v1.CreateProjectRequest{Name: name, Description: description})
	return made.GetProject(), err
}
