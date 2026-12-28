package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"

	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
)

const (
	MaxFile = 20 << 20

	maxFiles    = 1 << 30
	maxKey      = 64
	uploadLimit = 2 * time.Minute
)

type File struct {
	RunID     string `json:"run"`
	Token     string `json:"token"`
	Name      string `json:"name"`
	Step      string `json:"step,omitempty"`
	Milestone string `json:"milestone,omitempty"`
	// Key это Idempotency-Key: платформа узнаёт по нему повтор.
	Key string `json:"key"`

	Path string `json:"path"`
	Size int64  `json:"size"`
}

type Files struct {
	box       *box
	dir       string
	http      *http.Client
	serverURL string

	mu   sync.Mutex
	used int64
}

func OpenFiles(dataDir string, client *http.Client, serverURL string) (*Files, error) {
	b, err := openBox(filepath.Join(dataDir, "uploads"), "files", 0)
	if err != nil {
		return nil, err
	}
	f := &Files{box: b, dir: filepath.Join(dataDir, "files"), http: client, serverURL: serverURL}
	if err := f.load(); err != nil {
		return nil, errors.Join(err, b.queue.Close())
	}
	return f, nil
}

func (f *Files) load() error {
	if f.box.queue.Len() == 0 {
		// Очередь пуста, значит, оставшиеся файлы ничьи: агент упал посреди приёма.
		if err := os.RemoveAll(f.dir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			f.used += info.Size()
		}
	}
	return nil
}

func (f *Files) Close() error { return f.box.queue.Close() }

func (f *Files) Put(file File, body io.Reader) (string, error) {
	if len(file.Key) > maxKey {
		return "", fmt.Errorf("Idempotency-Key is longer than %d characters: %w", maxKey, errs.Invalid)
	}
	if file.Key == "" {
		file.Key = id.New()
	}
	run, err := uuid.Parse(file.RunID)
	if err != nil {
		return "", err
	}
	// Место занимаем заранее: размер из заголовка мог быть неправдой.
	if err := f.take(MaxFile); err != nil {
		return "", err
	}
	file.Path, file.Size, err = f.save(body)
	_ = f.take(file.Size - MaxFile)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(file)
	if err == nil {
		err = f.box.queue.Push(raw)
	}
	if err != nil {
		f.remove(file)
		return "", err
	}
	return uuid.NewSHA1(run, []byte(file.Key)).String(), nil
}

func (f *Files) take(n int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n > 0 && f.used+n > maxFiles {
		return fmt.Errorf("agent keeps too many files that are not sent yet: %w", errs.Exhausted)
	}
	f.used += n
	return nil
}

func (f *Files) save(body io.Reader) (path string, size int64, err error) {
	out, err := os.CreateTemp(f.dir, "file-*")
	if err != nil {
		return "", 0, err
	}
	size, err = io.Copy(out, body)
	if err == nil {
		err = out.Sync()
	}
	if err := errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(out.Name())
		return "", 0, err
	}
	return filepath.Base(out.Name()), size, nil
}

func (f *Files) remove(file File) {
	if err := os.Remove(filepath.Join(f.dir, file.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove sent file", "err", err)
	}
	_ = f.take(-file.Size)
}

func (f *Files) Drain(ctx context.Context, limit time.Duration) bool { return f.box.drain(ctx, limit) }

func (f *Files) Run(ctx context.Context) error {
	return f.box.run(ctx, 1, 0, func(ctx context.Context, records [][]byte) error {
		var file File
		if err := json.Unmarshal(records[0], &file); err != nil {
			slog.ErrorContext(ctx, "queue record is not readable, dropped", "err", err)
			return nil
		}
		if err := f.upload(ctx, file); err != nil {
			return err
		}
		f.remove(file)
		return nil
	})
}

// upload возвращает ошибку, только если стоит повторить.
func (f *Files) upload(ctx context.Context, file File) error {
	ctx, cancel := context.WithTimeout(ctx, uploadLimit)
	defer cancel()
	body, err := os.Open(filepath.Join(f.dir, filepath.Base(file.Path)))
	if errors.Is(err, os.ErrNotExist) {
		return nil // отправили, но не успели подтвердить
	}
	if err != nil {
		return err
	}
	defer body.Close()
	query := url.Values{"step": {file.Step}, "milestone": {file.Milestone}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, f.serverURL+"/files/"+url.PathEscape(file.Name)+"?"+query.Encode(), body)
	if err != nil {
		slog.ErrorContext(ctx, "file cannot be sent, dropped", "run", file.RunID, "err", err)
		return nil
	}
	req.ContentLength = file.Size
	req.Header.Set("Authorization", "Bearer "+file.Token)
	req.Header.Set("Idempotency-Key", file.Key)
	resp, err := f.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
	switch {
	case resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode >= 500:
		return fmt.Errorf("upload file: %s: %s", resp.Status, answer)
	default:
		slog.ErrorContext(ctx, "platform refused a file, dropped", "run", file.RunID, "status", resp.StatusCode, "answer", string(answer))
		return nil
	}
}
