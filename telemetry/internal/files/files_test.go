package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/queue"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
)

var png = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...)

func endpoint(t *testing.T) string {
	t.Helper()
	address := os.Getenv("TEST_S3_URL")
	switch {
	case address != "":
		return address
	case os.Getenv("CI") != "":
		t.Fatal("TEST_S3_URL is not set")
	default:
		t.Skip("TEST_S3_URL is not set")
	}
	return ""
}

type fixture struct {
	*rpctest.Server
	store        *Store
	queue        *queue.Queue
	temp         string
	project, run string
}

func start(t *testing.T, address string) *fixture {
	t.Helper()
	store, err := NewStore(Config{Endpoint: address, Bucket: "test-" + strings.ToLower(rand.Text()), AccessKey: "test", SecretKey: "testtest"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := queue.Open(t.TempDir(), queue.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	f := &fixture{store: store, queue: q, temp: t.TempDir(), project: id.New(), run: id.New()}
	h, err := NewHandler(store, q, f.temp)
	if err != nil {
		t.Fatal(err)
	}
	f.Server = rpctest.New(t, func(*connect.Server) {}, rpctest.WithRoutes(func(s *rpctest.Server, mux *http.ServeMux) { h.Routes(mux, s.Auth) }))
	return f
}

func withS3(t *testing.T) *fixture {
	t.Helper()
	f := start(t, endpoint(t))
	if err := f.store.EnsureBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

type reply struct {
	*http.Response
	body []byte
}

func (f *fixture) do(t *testing.T, method, path, credential, key string, body io.Reader) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+credential)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return reply{resp, raw}
}

func (f *fixture) token() string { return f.Token(auth.ForRun(f.run, f.project, "s1")) }

func (f *fixture) upload(t *testing.T, name, key string, content []byte) (reply, answer) {
	t.Helper()
	r := f.do(t, http.MethodPut, "/files/"+name, f.token(), key, bytes.NewReader(content))
	var a answer
	if r.StatusCode == http.StatusOK {
		if err := json.Unmarshal(r.body, &a); err != nil {
			t.Fatal(err)
		}
	}
	return r, a
}

func (f *fixture) events(t *testing.T) []*v1.Event {
	t.Helper()
	var out []*v1.Event
	for range f.queue.Len() {
		b, err := f.queue.Next(t.Context(), 1, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		rec := new(v1.RunEvents)
		if err := proto.Unmarshal(b.Records[0], rec); err != nil {
			t.Fatal(err)
		}
		if rec.GetRunId() != f.run {
			t.Fatalf("event of run %s", rec.GetRunId())
		}
		out = append(out, rec.GetEvents()...)
	}
	f.queue.Retry()
	return out
}

func TestUploadAndDownload(t *testing.T) {
	f := withS3(t)
	r, a := f.upload(t, url.PathEscape("../папка/скрин 1.png")+"?step=Pay&milestone=Payment", "", png)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", r.StatusCode, r.body)
	}
	got := f.events(t)
	if len(got) != 1 {
		t.Fatalf("events %v", got)
	}
	file := got[0].GetFileAttached()
	if file.GetName() != "скрин 1.png" || file.GetContentType() != "image/png" || file.GetSize() != int32(len(png)) ||
		file.GetStep() != "Pay" || file.GetMilestone() != "Payment" || file.GetFileId() != a.ID || got[0].GetId() != "file-"+a.ID {
		t.Fatalf("event %v", got[0])
	}
	reader := f.Token(rpctest.Key("k", []string{f.project}, auth.RunsRead))
	d := f.do(t, http.MethodGet, a.URL, reader, "", nil)
	if d.StatusCode != http.StatusOK || !bytes.Equal(d.body, png) || d.Header.Get("Content-Type") != "image/png" ||
		!strings.HasPrefix(d.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("%d, %v", d.StatusCode, d.Header)
	}
	// Страница от имени платформы не откроется.
	_, a = f.upload(t, "x.png", "", []byte("<html><script>alert(1)</script></html>"))
	d = f.do(t, http.MethodGet, a.URL, reader, "", nil)
	if !strings.HasPrefix(d.Header.Get("Content-Disposition"), "attachment") || d.Header.Get("X-Content-Type-Options") != "nosniff" || d.Header.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("html is served with %v", d.Header)
	}
	left, _ := os.ReadDir(f.temp)
	if len(left) != 0 {
		t.Fatalf("%d temporary files are left", len(left))
	}
}

func TestDownloadAccess(t *testing.T) {
	f := withS3(t)
	_, a := f.upload(t, "x.png", "", png)
	for name, tc := range map[string]struct {
		credential, path string
		want             int
	}{
		"user":             {f.Token(rpctest.User), a.URL, 200},
		"other project":    {f.Token(rpctest.Key("k", []string{id.New()}, auth.RunsRead)), a.URL, 404},
		"other permission": {f.Token(rpctest.Key("k", nil, auth.RunsStart)), a.URL, 403},
		"run token":        {f.token(), a.URL, 403},
		"nobody":           {"x", a.URL, 401},
		"missing":          {f.Token(rpctest.User), "/files/" + f.project + "/" + f.run + "/" + id.New(), 404},
		"not an id":        {f.Token(rpctest.User), "/files/" + f.project + "/" + f.run + "/..%2F" + id.New(), 404},
	} {
		if r := f.do(t, http.MethodGet, tc.path, tc.credential, "", nil); r.StatusCode != tc.want {
			t.Errorf("%s: %d, want %d", name, r.StatusCode, tc.want)
		}
	}
	if r := f.do(t, http.MethodPut, "/files/x", f.Token(rpctest.User), "", bytes.NewReader(png)); r.StatusCode != http.StatusForbidden {
		t.Errorf("user uploads: %d", r.StatusCode)
	}
}

func TestRepeatedUpload(t *testing.T) {
	f := withS3(t)
	_, first := f.upload(t, "a.png", "key-1", png)
	r, second := f.upload(t, "a.png", "key-1", png)
	if r.StatusCode != http.StatusOK || first != second {
		t.Fatalf("%d, %v and %v", r.StatusCode, first, second)
	}
	got := f.events(t)
	if len(got) != 2 || got[0].GetId() != got[1].GetId() {
		t.Fatalf("events must share an id: %v", got)
	}
	if r, _ := f.upload(t, "a.png", "key-1", append(png, 1)); r.StatusCode != http.StatusConflict {
		t.Fatalf("other content: %d %s", r.StatusCode, r.body)
	}
	if _, other := f.upload(t, "a.png", "key-2", png); other.ID == first.ID {
		t.Fatal("another key gave the same file")
	}
}

func TestSizeAndQuota(t *testing.T) {
	f := withS3(t)
	big := bytes.Repeat([]byte("x"), MaxSize+1)
	if r, _ := f.upload(t, "big", "", big); r.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("20 MB and a byte: %d", r.StatusCode)
	}
	for i := range 5 {
		if r, _ := f.upload(t, "big", fmt.Sprint(i), big[1:]); r.StatusCode != http.StatusOK {
			t.Fatalf("file %d of 20 MB: %d %s", i, r.StatusCode, r.body)
		}
	}
	if r, _ := f.upload(t, "one more", "", png); r.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(r.body), "too many files") {
		t.Fatalf("over the quota: %d %s", r.StatusCode, r.body)
	}
	// Повтор уже принятого квоту не тратит.
	if r, _ := f.upload(t, "big", "0", big[1:]); r.StatusCode != http.StatusOK {
		t.Fatalf("repeat over the quota: %d %s", r.StatusCode, r.body)
	}
}

func TestStorageIsDown(t *testing.T) {
	f := start(t, "http://127.0.0.1:1")
	if r, _ := f.upload(t, "a.png", "", png); r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", r.StatusCode, r.body)
	}
	if got := f.events(t); len(got) != 0 {
		t.Fatalf("event about a file that was not saved: %v", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := f.store.EnsureBucket(ctx); err == nil {
		t.Fatal("bucket was created without a server")
	}
}

func TestOldFilesAreRemoved(t *testing.T) {
	f := withS3(t)
	_, a := f.upload(t, "a.png", "", png)
	user := f.Token(rpctest.User)
	if err := f.store.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := f.do(t, http.MethodGet, a.URL, user, "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("fresh file: %d", r.StatusCode)
	}
	if err := f.store.removeBefore(t.Context(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r := f.do(t, http.MethodGet, a.URL, user, "", nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("old file: %d", r.StatusCode)
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"a.png": "a.png", "../../etc/passwd": "passwd", `C:\tmp\x.har`: "x.har", "": "file", "..": "file", "/": "file",
		"a\nb": "ab", strings.Repeat("я", 300): strings.Repeat("я", 200),
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
