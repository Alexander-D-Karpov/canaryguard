package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/errs"
)

const (
	MaxSize = 20 << 20

	maxPerRun      = 50
	maxBytesPerRun = 100 << 20
	keepFiles      = 14 * 24 * time.Hour

	metaName   = "name"
	metaSHA256 = "sha256"
)

// ErrQuota значит, что у запуска уже слишком много файлов.
var ErrQuota = errors.New("run has too many files")

type Config struct {
	Endpoint  string // http://s3:8333
	Bucket    string
	AccessKey string
	SecretKey string
}

// Store складывает файлы под ключами <проект>/<запуск>/<файл>.
type Store struct {
	client *minio.Client
	bucket string
}

// NewStore не ходит в сеть: события должны приниматься, даже если S3 лежит.
func NewStore(cfg Config) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("S3_ENDPOINT %q must look like http://host:port", cfg.Endpoint)
	}
	client, err := minio.New(u.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: u.Scheme == "https", Region: "us-east-1", BucketLookup: minio.BucketLookupPath, MaxRetries: 2,
	})
	if err != nil {
		return nil, err
	}
	return &Store{client, cfg.Bucket}, nil
}

// EnsureBucket создаёт бакет, повторяя попытки, пока S3 не ответит.
func (s *Store) EnsureBucket(ctx context.Context) error {
	pause := backoff.Backoff{Min: 200 * time.Millisecond, Max: 30 * time.Second}
	for {
		err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{})
		switch code := minio.ToErrorResponse(err).Code; {
		case err == nil, code == "BucketAlreadyOwnedByYou", code == "BucketAlreadyExists":
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}
		slog.WarnContext(ctx, "s3 is not ready", "err", err)
		if err := pause.Wait(ctx); err != nil {
			return err
		}
	}
}

type File struct {
	Project, Run, ID string

	Name        string
	ContentType string
	Size        int64
	SHA256      string
}

func (f File) prefix() string { return f.Project + "/" + f.Run + "/" }
func (f File) key() string    { return f.prefix() + f.ID }

// Put записывает файл. Повтор с тем же содержимым ничего не меняет, с другим
// возвращает errs.Conflict.
func (s *Store) Put(ctx context.Context, f File, body io.Reader) error {
	info, err := s.client.StatObject(ctx, s.bucket, f.key(), minio.StatObjectOptions{})
	switch {
	case err == nil && info.UserMetadata["Sha256"] == f.SHA256:
		return nil
	case err == nil:
		return fmt.Errorf("another file was already uploaded with this Idempotency-Key: %w", errs.Conflict)
	case !isMissing(err):
		return unavailable(err)
	}
	if err := s.checkQuota(ctx, f); err != nil {
		return err
	}
	_, err = s.client.PutObject(ctx, s.bucket, f.key(), body, f.Size, minio.PutObjectOptions{
		ContentType: f.ContentType, PartSize: 2 * MaxSize, // одной частью, без сборки из кусков
		// Заголовки понимают только латиницу, поэтому имя кодируем.
		UserMetadata: map[string]string{metaName: url.PathEscape(f.Name), metaSHA256: f.SHA256},
	})
	if err != nil {
		return unavailable(err)
	}
	return nil
}

func (s *Store) checkQuota(ctx context.Context, f File) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	count, total := 1, f.Size
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: f.prefix(), Recursive: true}) {
		if o.Err != nil {
			return unavailable(o.Err)
		}
		count, total = count+1, total+o.Size
		if count > maxPerRun || total > maxBytesPerRun {
			return fmt.Errorf("%w: at most %d files and %d MB in total", ErrQuota, maxPerRun, maxBytesPerRun>>20)
		}
	}
	return nil
}

// Content это открытый файл. Закрывает его вызывающий.
type Content struct {
	File
	io.ReadSeekCloser
	ModTime time.Time
}

func (s *Store) Get(ctx context.Context, project, run, fileID string) (*Content, error) {
	f := File{Project: project, Run: run, ID: fileID}
	obj, err := s.client.GetObject(ctx, s.bucket, f.key(), minio.GetObjectOptions{})
	if err != nil {
		return nil, unavailable(err)
	}
	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		if isMissing(err) {
			return nil, fmt.Errorf("file %s: %w", fileID, errs.NotFound)
		}
		return nil, unavailable(err)
	}
	f.ContentType, f.Size = info.ContentType, info.Size
	if f.Name, err = url.PathUnescape(info.UserMetadata["Name"]); err != nil || f.Name == "" {
		f.Name = fileID
	}
	return &Content{File: f, ReadSeekCloser: obj, ModTime: info.LastModified}, nil
}

func (s *Store) Clean(ctx context.Context) error {
	return s.removeBefore(ctx, time.Now().Add(-keepFiles))
}

func (s *Store) removeBefore(ctx context.Context, deadline time.Time) error {
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			return unavailable(o.Err)
		}
		if o.LastModified.Before(deadline) {
			if err := s.client.RemoveObject(ctx, s.bucket, o.Key, minio.RemoveObjectOptions{}); err != nil {
				return unavailable(err)
			}
		}
	}
	return nil
}

func isMissing(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == "NoSuchKey" || code == "NotFound" || strings.HasPrefix(code, "NoSuchBucket")
}

func unavailable(err error) error {
	return fmt.Errorf("file storage does not answer, %v: %w", err, errs.Unavailable)
}
