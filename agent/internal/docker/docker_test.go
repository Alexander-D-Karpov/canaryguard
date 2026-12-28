package docker

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"go.akarpov.ru/canaryguard/common/id"
)

const image = "alpine:3.23"

func engine(t *testing.T) *Engine {
	t.Helper()
	if os.Getenv("DOCKER_TEST") == "" {
		t.Skip("DOCKER_TEST is not set")
	}
	e, err := New(t.Context(), "test-"+id.New(), "bridge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if err := e.Pull(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	return e
}

type outcome struct {
	Exit
	stdout, stderr string
}

func (e *Engine) execute(t *testing.T, s Spec) outcome {
	t.Helper()
	s.RunID, s.Image = id.New(), image
	if s.MemoryMB == 0 {
		s.MemoryMB = 64
	}
	if s.Pids == 0 {
		s.Pids = 50
	}
	s.CPUMillis = 1000
	c, err := e.Create(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := e.Remove(context.Background(), c); err != nil {
			t.Error(err)
		}
	}()
	if err := e.Start(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := e.Output(t.Context(), c, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if err := e.Wait(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	exit, err := e.Inspect(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return outcome{exit, stdout.String(), stderr.String()}
}

func TestExitCodeAndOutput(t *testing.T) {
	e := engine(t)
	got := e.execute(t, Spec{Command: []string{"sh", "-c", "echo $WHO; echo bad >&2; exit 3"}, Env: []string{"WHO=me"}})
	if got.Code != 3 || got.OOM || got.stdout != "me\n" || got.stderr != "bad\n" {
		t.Fatalf("%+v", got)
	}
}

func TestMemoryLimit(t *testing.T) {
	e := engine(t)
	// Растём до 64 МиБ постепенно, чтобы среда выполнения успела начать наблюдение за cgroup.
	const fill = "x=aaaaaaaaaaaaaaaa; for i in $(seq 1 22); do x=$x$x; sleep 0.03; done"
	got := e.execute(t, Spec{Command: []string{"sh", "-c", fill}, MemoryMB: 32})
	if got.Code != 137 || !got.OOM {
		t.Fatalf("%+v", got.Exit)
	}
}

func TestKilledWithoutOOM(t *testing.T) {
	got := engine(t).execute(t, Spec{Command: []string{"sh", "-c", "kill -9 $$"}})
	if got.Code != 137 || got.OOM {
		t.Fatalf("%+v", got.Exit)
	}
}

func TestInspectDelayedOOM(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/containers/test/json") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"State":{"ExitCode":137,"OOMKilled":%t}}`, reads.Add(1) >= 3)
	}))
	defer server.Close()
	api, err := client.New(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithAPIVersion("1.51"))
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	e := &Engine{api: api}
	exit, err := e.Inspect(t.Context(), "test")
	if err != nil || exit.Code != 137 || !exit.OOM || reads.Load() != 3 {
		t.Fatalf("exit %+v, err %v, inspections %d", exit, err, reads.Load())
	}
}

func TestProcessLimit(t *testing.T) {
	e := engine(t)
	got := e.execute(t, Spec{Command: []string{"sh", "-c", "for i in $(seq 40); do sleep 2 & done; wait"}, Pids: 10})
	if !strings.Contains(got.stderr, "can't fork") {
		t.Fatalf("%+v", got)
	}
}

func TestNoPrivileges(t *testing.T) {
	e := engine(t)
	got := e.execute(t, Spec{Command: []string{"sh", "-c", "grep -E 'CapEff|CapBnd|NoNewPrivs' /proc/self/status; ls /var/run/docker.sock; mount -t tmpfs none /mnt"}})
	if !strings.Contains(got.stdout, "CapEff:\t0000000000000000") || !strings.Contains(got.stdout, "CapBnd:\t0000000000000000") ||
		!strings.Contains(got.stdout, "NoNewPrivs:\t1") || strings.Contains(got.stdout, "docker.sock") || got.Code == 0 {
		t.Fatalf("%+v", got)
	}
}

// Тест, который ничего не знает о сигналах, всё равно останавливается быстро:
// первым процессом идёт init.
func TestStopIsQuick(t *testing.T) {
	e := engine(t)
	c, err := e.Create(t.Context(), Spec{RunID: id.New(), Image: image, Command: []string{"sleep", "600"}, CPUMillis: 500, MemoryMB: 32, Pids: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Remove(context.Background(), c)
	if err := e.Start(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := e.Stop(t.Context(), c, 10*time.Second); err != nil || time.Since(began) > 5*time.Second {
		t.Fatalf("stopped in %v, %v", time.Since(began), err)
	}
	left, err := e.Leftovers(t.Context())
	if err != nil || len(left) != 1 || left[0].ID != c {
		t.Fatalf("%v, %v", left, err)
	}
	// Агент другой платформы на этой же машине может называться так же.
	left, err = (&Engine{e.api, e.agent, "another-network"}).Leftovers(t.Context())
	if err != nil || len(left) != 0 {
		t.Fatalf("a namesake claims our containers: %v, %v", left, err)
	}
}

func TestBadImages(t *testing.T) {
	e := engine(t)
	if err := e.Pull(t.Context(), "canaryguard/no-such-image:1"); err == nil {
		t.Fatal("image that does not exist was pulled")
	} else if t.Log(err); !strings.Contains(err.Error(), "image cannot be pulled") {
		t.Fatal(err)
	}
	if out, err := exec.Command("docker", "tag", image, "canaryguard/local-only:local").CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	defer exec.Command("docker", "rmi", "canaryguard/local-only:local").Run()
	began := time.Now()
	if err := e.Pull(t.Context(), "canaryguard/local-only:local"); err != nil || time.Since(began) > time.Second {
		t.Fatalf("%v, %v", err, time.Since(began))
	}
	// Без тега сначала спрашивает реестр, но местный образ выручает.
	if out, err := exec.Command("docker", "tag", image, "canaryguard/local-only").CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	defer exec.Command("docker", "rmi", "canaryguard/local-only").Run()
	if err := e.Pull(t.Context(), "canaryguard/local-only"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Create(t.Context(), Spec{RunID: id.New(), Image: "canaryguard/gone:1", MemoryMB: 32, Pids: 5}); err == nil {
		t.Fatal("created from nothing")
	}
}

func TestFloating(t *testing.T) {
	for image, want := range map[string]bool{
		"alpine": true, "alpine:latest": true, "alpine:3.23": false, "localhost:5000/shop": true, "localhost:5000/shop:1": false,
		"alpine@sha256:abc": false, "a/b/c:v1": false,
	} {
		if floating(image) != want {
			t.Errorf("%s: %v", image, !want)
		}
	}
}
