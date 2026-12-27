package send

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"go.akarpov.ru/canaryguard/notifier/internal/channel"
)

const token = "123456789:AAEhBOweik6ad9r_QXMENQjcrGbqCr4K-bc"

type request struct {
	path   string
	header http.Header
	body   []byte
}

func receiver(t *testing.T, answer func(http.ResponseWriter)) (*httptest.Server, *[]request) {
	t.Helper()
	var got []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, request{r.URL.Path, r.Header, body})
		answer(w)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func ok(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"ok":true}`) }

func failure() Message {
	at := time.Date(2026, 12, 27, 15, 4, 0, 0, time.UTC)
	return Message{
		ID: "d1", Kind: Failure, CreatedAt: at, ProjectID: "p1", ScenarioID: "s1", Scenario: "Checkout <main>", RunID: "r1", Status: "FAILED",
		Reason: "Pay: payment service answered 502", StartedAt: at.Add(-time.Minute), FinishedAt: at, InARow: 3, Since: at.Add(-14 * time.Minute),
	}
}

func TestTelegram(t *testing.T) {
	srv, got := receiver(t, ok)
	s := New("https://canary.example.com/", srv.URL, true)
	if _, err := s.Send(t.Context(), channel.Target{Kind: channel.Telegram, Address: "-100", Secret: token}, failure()); err != nil {
		t.Fatal(err)
	}
	var body struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	r := (*got)[0]
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	want := "Checkout <main>: test failed\nPay: payment service answered 502\n3 failures in a row since Dec 27 14:50 UTC\nhttps://canary.example.com/runs/r1"
	if r.path != "/bot"+token+"/sendMessage" || body.ChatID != "-100" || body.Text != want {
		t.Fatalf("%s\n%s", r.path, body.Text)
	}
}

func TestSlackAndRecovery(t *testing.T) {
	srv, got := receiver(t, ok)
	m := failure()
	m.Kind, m.Status, m.InARow = Recovery, "PASSED", 0
	if _, err := New("https://c", "", true).Send(t.Context(), channel.Target{Kind: channel.Slack, Secret: srv.URL + "/services/T/B/x"}, m); err != nil {
		t.Fatal(err)
	}
	if body := string((*got)[0].body); body != `{"text":"Checkout &lt;main&gt; works again\nIt was down for 14 min\nhttps://c/runs/r1"}` {
		t.Fatal(body)
	}
}

func TestWebhookIsSignedAndStable(t *testing.T) {
	srv, got := receiver(t, ok)
	s, to := New("https://c", "", true), channel.Target{Kind: channel.Webhook, Address: srv.URL + "/hook", Secret: "key"}
	for range 2 {
		if _, err := s.Send(t.Context(), to, failure()); err != nil {
			t.Fatal(err)
		}
	}
	first, second := (*got)[0], (*got)[1]
	mac := hmac.New(sha256.New, []byte("key"))
	mac.Write(first.body)
	if first.header.Get("X-CanaryGuard-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) || first.header.Get("Idempotency-Key") != "d1" {
		t.Fatalf("headers %v", first.header)
	}
	if string(first.body) != string(second.body) {
		t.Fatal("repeat has another body")
	}
	var p payload
	if err := json.Unmarshal(first.body, &p); err != nil || p.Event != "failure" || p.Run.URL != "https://c/runs/r1" || p.Scenario.Name != "Checkout <main>" || p.InARow != 3 {
		t.Fatalf("%s", first.body)
	}
}

func TestAnswers(t *testing.T) {
	telegram := channel.Target{Kind: channel.Telegram, Address: "1", Secret: token}
	for name, tc := range map[string]struct {
		status     int
		header     string
		body       string
		final      bool
		detail     string
		retryAfter time.Duration
	}{
		"wrong chat": {400, "", `{"ok":false,"description":"Bad Request: chat not found"}`, true, "HTTP 400: Bad Request: chat not found", 0},
		"too often":  {429, "", `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":17}}`, false, "HTTP 429: Too Many Requests", 17 * time.Second},
		"broken":     {502, "3", "<html>", false, "HTTP 502: <html>", 3 * time.Second},
		"leak":       {404, "", `{"description":"no bot ` + token + `"}`, true, "HTTP 404: no bot ***", 0},
		"redirect":   {302, "", "", true, "HTTP 302: redirects are not followed, use the final address", 0},
	} {
		srv, got := receiver(t, func(w http.ResponseWriter) {
			w.Header().Set("Location", "http://127.0.0.1:1/")
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		})
		_, err := New("https://c", srv.URL, true).Send(t.Context(), telegram, failure())
		e, isOurs := errors.AsType[*Error](err)
		if !isOurs || e.Final != tc.final || e.Detail != tc.detail || e.RetryAfter != tc.retryAfter || len(*got) != 1 {
			t.Errorf("%s: %+v, %d requests", name, e, len(*got))
		}
	}
}

func TestErrorsHideSecrets(t *testing.T) {
	s := New("https://c", "http://127.0.0.1:1", true)
	for _, to := range []channel.Target{
		{Kind: channel.Telegram, Address: "1", Secret: token},
		{Kind: channel.Slack, Secret: "http://127.0.0.1:1/services/SECRET"},
		{Kind: channel.Slack, Secret: "http://no-such-host.invalid/services/SECRET"},
	} {
		_, err := s.Send(t.Context(), to, failure())
		if err == nil || strings.Contains(err.Error(), "AAEhBO") || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%v", err)
		}
		t.Log(err)
	}
}

func TestInternalAddressesAreClosed(t *testing.T) {
	srv, got := receiver(t, ok)
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	s := New("https://c", "", false)
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]", "[::ffff:127.0.0.1]", "0.0.0.0", "2130706433"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		_, err := s.Send(ctx, channel.Target{Kind: channel.Webhook, Address: "http://" + host + ":" + port}, failure())
		cancel()
		if err == nil {
			t.Errorf("%s is reachable", host)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("%d requests came through", len(*got))
	}
	for ip, want := range map[string]bool{
		"149.154.167.220": true, "2001:67c:4e8:f004::9": true, "10.1.2.3": false, "172.17.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "fd00::1": false, "fe80::1": false, "224.0.0.1": false, "64:ff9b::a00:1": false, "::": false, "255.255.255.255": false,
		"::ffff:10.0.0.1": false,
	} {
		if public(netip.MustParseAddr(ip)) != want {
			t.Errorf("%s: want public = %v", ip, want)
		}
	}
}

func TestHuman(t *testing.T) {
	for d, want := range map[time.Duration]string{40 * time.Second: "40 s", 14 * time.Minute: "14 min", 125 * time.Minute: "2 h 5 min", 50 * time.Hour: "2 d 2 h"} {
		if got := human(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}
