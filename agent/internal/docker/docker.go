package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"go.akarpov.ru/canaryguard/common/backoff"
)

const (
	runLabel     = "canaryguard.run"
	agentLabel   = "canaryguard.agent"
	networkLabel = "canaryguard.network"
	pullLimit    = 10 * time.Minute
)

// ErrNoImage значит, что образа нет ни в реестре, ни на этой машине.
var ErrNoImage = errors.New("image cannot be pulled")

type Spec struct {
	RunID     string
	Image     string
	Command   []string
	Env       []string
	CPUMillis int32
	MemoryMB  int32
	Pids      int32
}

type Exit struct {
	Code int32
	OOM  bool
}

type Leftover struct {
	ID, RunID string
	CreatedAt time.Time
}

type Engine struct {
	api *client.Client
	// На одном хосте агенты разных сетей могут иметь одинаковое имя.
	agent, network string
}

// New подключается к Docker, адрес берёт из DOCKER_HOST.
func New(ctx context.Context, agent, network string) (*Engine, error) {
	api, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	if _, err := api.Ping(ctx, client.PingOptions{}); err != nil {
		_ = api.Close()
		return nil, fmt.Errorf("docker does not answer: %w", err)
	}
	return &Engine{api, agent, network}, nil
}

func (e *Engine) Close() error { return e.api.Close() }

// Pull обновляет latest и образы без тега. Для фиксированного тега приоритет у локальной сборки.
func (e *Engine) Pull(ctx context.Context, image string) error {
	local := e.has(ctx, image)
	if local && !floating(image) {
		return nil
	}
	pullCtx, cancel := context.WithTimeout(ctx, pullLimit)
	defer cancel()
	err := e.pull(pullCtx, image)
	if err == nil || local {
		return nil // реестр молчит, но рабочий образ уже есть
	}
	if pullCtx.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("not finished in %v", pullLimit)
	}
	return fmt.Errorf("%w: %v", ErrNoImage, err)
}

func (e *Engine) has(ctx context.Context, image string) bool {
	_, err := e.api.ImageInspect(ctx, image)
	return err == nil
}

func (e *Engine) pull(ctx context.Context, image string) error {
	resp, err := e.api.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer resp.Close()
	return resp.Wait(ctx)
}

func floating(image string) bool {
	if strings.Contains(image, "@") {
		return false
	}
	name := image[strings.LastIndex(image, "/")+1:]
	_, tag, ok := strings.Cut(name, ":")
	return !ok || tag == "latest"
}

// Тест получает только сеть агента и ограниченные ресурсы, без монтирования каталогов хоста.
func (e *Engine) Create(ctx context.Context, s Spec) (string, error) {
	memory, pids := int64(s.MemoryMB)<<20, int64(s.Pids)
	created, err := e.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: "canary-" + s.RunID,
		Config: &container.Config{
			Image: s.Image, Cmd: s.Command, Env: s.Env,
			Labels: map[string]string{runLabel: s.RunID, agentLabel: e.agent, networkLabel: e.network},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: container.NetworkMode(e.network),
			CapDrop:     []string{"ALL"},
			SecurityOpt: []string{"no-new-privileges"},
			// Первым процессом идёт init: он передаёт тесту SIGTERM и убирает
			// зомби, которых оставляет браузер.
			Init: new(true),
			// Браузеру мало обычных 64 МБ. Считается вместе с памятью.
			ShmSize:   memory / 2,
			LogConfig: container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "1"}},
			Resources: container.Resources{
				NanoCPUs: int64(s.CPUMillis) * 1e6, Memory: memory, MemorySwap: memory, PidsLimit: &pids,
			},
		},
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func (e *Engine) Start(ctx context.Context, id string) error {
	_, err := e.api.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}

func (e *Engine) Output(ctx context.Context, id string, stdout, stderr io.Writer) error {
	logs, err := e.api.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return err
	}
	defer logs.Close()
	_, err = stdcopy.StdCopy(stdout, stderr, logs)
	return err
}

// Wait ждёт, пока контейнер завершится. Если Docker перезапустили, ждёт дальше.
func (e *Engine) Wait(ctx context.Context, id string) error {
	pause := backoff.Backoff{Min: 200 * time.Millisecond, Max: 5 * time.Second}
	for {
		wait := e.api.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
		select {
		case <-wait.Result:
			return nil
		case err := <-wait.Error:
			if errdefs.IsNotFound(err) {
				return fmt.Errorf("container was removed: %w", err)
			}
		}
		if err := pause.Wait(ctx); err != nil {
			return err
		}
	}
}

// Stop просит контейнер завершиться, а через grace убивает.
func (e *Engine) Stop(ctx context.Context, id string, grace time.Duration) error {
	_, err := e.api.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: new(int(grace.Seconds()))})
	return err
}

func (e *Engine) Inspect(ctx context.Context, id string) (Exit, error) {
	exit, err := e.inspectOnce(ctx, id)
	if err != nil || exit.OOM || exit.Code != 128+9 {
		return exit, err
	}

	// Docker может записать событие OOM уже после выхода процесса.
	// Сам по себе SIGKILL не отличает нехватку памяти от внешней остановки.
	confirm, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for delay := 25 * time.Millisecond; delay <= 400*time.Millisecond; delay *= 2 {
		if backoff.Sleep(confirm, delay) != nil {
			break
		}
		next, err := e.inspectOnce(confirm, id)
		if err != nil || next.Code != exit.Code {
			break
		}
		if next.OOM {
			return next, nil
		}
	}
	return exit, nil
}

func (e *Engine) inspectOnce(ctx context.Context, id string) (Exit, error) {
	got, err := e.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return Exit{}, err
	}
	s := got.Container.State
	return Exit{Code: int32(s.ExitCode), OOM: s.OOMKilled}, nil
}

// Remove удаляет контейнер, даже если он ещё работает.
func (e *Engine) Remove(ctx context.Context, id string) error {
	_, err := e.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (e *Engine) Leftovers(ctx context.Context) ([]Leftover, error) {
	list, err := e.api.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", agentLabel+"="+e.agent, networkLabel+"="+e.network),
	})
	if err != nil {
		return nil, err
	}
	var out []Leftover
	for _, c := range list.Items {
		out = append(out, Leftover{ID: c.ID, RunID: c.Labels[runLabel], CreatedAt: time.Unix(c.Created, 0)})
	}
	return out, nil
}
