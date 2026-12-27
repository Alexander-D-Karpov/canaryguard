package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/moby/moby/client"
)

type machine struct {
	api     *client.Client
	project string
}

func newMachine(project string) (*machine, error) {
	api, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &machine{api, project}, nil
}

func (m *machine) close() { _ = m.api.Close() }

func (m *machine) container(ctx context.Context, service string) (string, error) {
	list, err := m.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).
		Add("label", "com.docker.compose.project="+m.project, "com.docker.compose.service="+service, "com.docker.compose.oneoff=False")})
	if err != nil {
		return "", err
	}
	if len(list.Items) != 1 {
		return "", fmt.Errorf("%d containers of service %s, want 1", len(list.Items), service)
	}
	return list.Items[0].ID, nil
}

func (m *machine) stop(ctx context.Context, service string) error {
	id, err := m.container(ctx, service)
	if err != nil {
		return err
	}
	_, err = m.api.ContainerStop(ctx, id, client.ContainerStopOptions{})
	return err
}

func (m *machine) kill(ctx context.Context, service string) error {
	id, err := m.container(ctx, service)
	if err != nil {
		return err
	}
	_, err = m.api.ContainerKill(ctx, id, client.ContainerKillOptions{Signal: "SIGKILL"})
	return err
}

func (m *machine) start(ctx context.Context, service string) error {
	ctx = context.WithoutCancel(ctx)
	id, err := m.container(ctx, service)
	if err != nil {
		return err
	}
	_, err = m.api.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}

// unplug отключает агента от платформы, но не от сети с тестами. Возвращает
// функцию, которая включает связь обратно.
func (m *machine) unplug(ctx context.Context) (plug func() error, err error) {
	agent, err := m.container(ctx, "agent")
	if err != nil {
		return nil, err
	}
	network := m.project + "_edge"
	if _, err := m.api.NetworkDisconnect(ctx, network, client.NetworkDisconnectOptions{Container: agent, Force: true}); err != nil {
		return nil, err
	}
	return sync.OnceValue(func() error {
		_, err := m.api.NetworkConnect(context.WithoutCancel(ctx), network, client.NetworkConnectOptions{Container: agent})
		return err
	}), nil
}

type receiver struct {
	server *http.Server
	mu     sync.Mutex
	bodies []string
}

const hookPort = "9000"

func listen() (*receiver, error) {
	r := &receiver{}
	r.server = &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		r.mu.Lock()
		defer r.mu.Unlock()
		r.bodies = append(r.bodies, string(body))
	})}
	ln, err := net.Listen("tcp", ":"+hookPort)
	if err != nil {
		return nil, err
	}
	go func() { _ = r.server.Serve(ln) }()
	return r, nil
}

func (r *receiver) close() { _ = r.server.Close() }

func (r *receiver) count(parts ...string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
next:
	for _, b := range r.bodies {
		for _, p := range parts {
			if !strings.Contains(b, p) {
				continue next
			}
		}
		n++
	}
	return n
}
