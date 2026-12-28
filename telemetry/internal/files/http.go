package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/events"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/queue"
	"go.akarpov.ru/canaryguard/telemetry/internal/ingest"
)

const (
	maxName = 200
	maxKey  = 64
)

// Эти картинки браузер показывает сам, остальное только скачивает: страница от
// имени платформы открыться не должна.
var inline = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

type Handler struct {
	Store *Store
	Queue *queue.Queue
	// TempDir на том же диске, что и очередь. Сюда тело ложится до отправки в S3:
	// хеш и размер нужны раньше, чем сам файл.
	TempDir string
}

// NewHandler готовит папку для временных файлов и убирает оставшиеся от
// прошлого процесса.
func NewHandler(store *Store, q *queue.Queue, tempDir string) (*Handler, error) {
	if err := os.RemoveAll(tempDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return nil, err
	}
	return &Handler{store, q, tempDir}, nil
}

func (h *Handler) Routes(mux *http.ServeMux, a *auth.Authenticator) {
	mux.Handle("PUT /files/{name}", a.Require(auth.TelemetryWrite, http.HandlerFunc(h.upload)))
	mux.Handle("GET /files/{project}/{run}/{file}", a.Require(auth.RunsRead, http.HandlerFunc(h.download)))
}

type answer struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	out, err := h.save(w, r)
	if err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request) (answer, error) {
	who, key := auth.From(r.Context()), r.Header.Get("Idempotency-Key")
	if len(key) > maxKey {
		return answer{}, fmt.Errorf("Idempotency-Key is longer than %d characters: %w", maxKey, errs.Invalid)
	}
	step, milestone := r.URL.Query().Get("step"), r.URL.Query().Get("milestone")
	for _, s := range []string{step, milestone} {
		if utf8.RuneCountInString(s) > maxName || strings.ContainsRune(s, 0) {
			return answer{}, fmt.Errorf("step and milestone must be at most %d characters: %w", maxName, errs.Invalid)
		}
	}
	f := File{Project: who.Projects[0], Run: who.RunID, Name: cleanName(r.PathValue("name"))}
	if key == "" {
		f.ID = id.New()
	} else {
		run, err := uuid.Parse(who.RunID)
		if err != nil {
			return answer{}, fmt.Errorf("run %q: %w", who.RunID, errs.Invalid)
		}
		f.ID = uuid.NewSHA1(run, []byte(key)).String()
	}

	temp, err := os.CreateTemp(h.TempDir, "upload-*")
	if err != nil {
		return answer{}, err
	}
	defer func() {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
	}()
	if err := f.receive(temp, http.MaxBytesReader(w, r.Body, MaxSize)); err != nil {
		return answer{}, err
	}
	if err := h.Store.Put(r.Context(), f, temp); err != nil {
		return answer{}, err
	}
	// Файл уже в S3. Если упадём здесь, клиент не получит ответа, придёт ещё раз
	// с тем же ключом, и событие допишется.
	err = ingest.Push(h.Queue, who, &v1.Event{
		Id: "file-" + f.ID, Time: timestamppb.Now(),
		Kind: &v1.Event_FileAttached{FileAttached: &v1.FileAttached{
			FileId: f.ID, Name: f.Name, ContentType: f.ContentType, Size: int32(f.Size), Step: step, Milestone: milestone,
		}},
	})
	if err != nil {
		return answer{}, err
	}
	return answer{f.ID, "/files/" + f.key()}, nil
}

// receive пишет тело в temp и узнаёт размер, хеш и тип. Типу из заголовка не
// верим, смотрим на содержимое.
func (f *File) receive(temp *os.File, body io.Reader) error {
	hash := sha256.New()
	var err error
	if f.Size, err = io.Copy(io.MultiWriter(temp, hash), body); err != nil {
		return err
	}
	f.SHA256 = hex.EncodeToString(hash.Sum(nil))
	head := make([]byte, 512)
	n, err := temp.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	f.ContentType = http.DetectContentType(head[:n])
	_, err = temp.Seek(0, io.SeekStart)
	return err
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	var ids [3]string
	for i, what := range []string{"project", "run", "file"} {
		parsed, err := id.Parse(what, r.PathValue(what))
		if err != nil {
			h.fail(r.Context(), w, err)
			return
		}
		ids[i] = parsed
	}
	if err := auth.From(r.Context()).CheckProject(ids[0]); err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	f, err := h.Store.Get(r.Context(), ids[0], ids[1], ids[2])
	if err != nil {
		h.fail(r.Context(), w, err)
		return
	}
	defer f.Close()
	disposition := "attachment"
	if inline[f.ContentType] {
		disposition = "inline"
	}
	header := w.Header()
	header.Set("Content-Type", f.ContentType)
	header.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox")
	header.Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, "", f.ModTime, f)
}

func (h *Handler) fail(ctx context.Context, w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		status, err = http.StatusRequestEntityTooLarge, fmt.Errorf("file is larger than %d MB", MaxSize>>20)
	case errors.Is(err, ErrQuota):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, errs.Exhausted):
		w.Header().Set("Retry-After", events.RetryAfter)
		status = http.StatusTooManyRequests
	case errors.Is(err, errs.Unavailable):
		slog.ErrorContext(ctx, "files", "err", err)
		status, err = http.StatusServiceUnavailable, errors.New("file storage does not answer, try again later")
	case errors.Is(err, errs.Conflict):
		status = http.StatusConflict
	case errors.Is(err, errs.NotFound):
		status = http.StatusNotFound
	case errors.Is(err, errs.Invalid):
		status = http.StatusBadRequest
	case ctx.Err() != nil:
		return // клиент ушёл, отвечать некому
	default:
		slog.ErrorContext(ctx, "files", "err", err)
		err = errors.New("internal error")
	}
	http.Error(w, err.Error(), status)
}

// cleanName оставляет от имени то, что можно показать и сохранить: без папок и
// управляющих символов.
func cleanName(name string) string {
	name = path.Base(filepath.ToSlash(strings.ReplaceAll(name, `\`, "/")))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > maxName {
		name = string(r[:maxName])
	}
	if name == "" || name == "." || name == ".." || name == "/" {
		return "file"
	}
	return name
}
