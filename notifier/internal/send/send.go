package send

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.akarpov.ru/canaryguard/notifier/internal/channel"
)

const (
	timeLimit   = 10 * time.Second
	answerLimit = 4 << 10
	detailLimit = 300
)

type Kind string

const (
	Failure  Kind = "FAILURE"
	Recovery Kind = "RECOVERY"
	Test     Kind = "TEST"
)

type Message struct {
	// ID постоянный: при повторе получатель узнаёт по нему то же сообщение.
	ID        string
	Kind      Kind
	CreatedAt time.Time

	ProjectID  string
	ScenarioID string
	Scenario   string

	RunID      string
	Status     string
	Reason     string
	StartedAt  time.Time
	FinishedAt time.Time
	InARow     int
	Since      time.Time
}

type Error struct {
	Detail string
	// Final значит, что повторять бесполезно.
	Final bool
	// RetryAfter просил подождать сам получатель.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Detail }

type Sender struct {
	client      *http.Client
	publicURL   string
	telegramURL string
}

// New готовит отправку. publicURL нужен для ссылок в сообщениях.
func New(publicURL, telegramURL string, allowPrivate bool) *Sender {
	return &Sender{newClient(allowPrivate), strings.TrimRight(publicURL, "/"), strings.TrimRight(telegramURL, "/")}
}

// Send отправляет сообщение и возвращает ответ получателя. Ошибка всегда *Error,
// секретов в ней нет.
func (s *Sender) Send(ctx context.Context, to channel.Target, m Message) (detail string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()
	address, header := to.Address, http.Header{}
	var body []byte
	switch to.Kind {
	case channel.Telegram:
		address = s.telegramURL + "/bot" + to.Secret + "/sendMessage"
		body = encode(map[string]any{
			"chat_id": to.Address, "text": s.text(m), "link_preview_options": map[string]bool{"is_disabled": true},
		})
	case channel.Slack:
		address = to.Secret
		body = encode(map[string]any{"text": slackEscape.Replace(s.text(m))})
	default:
		body = encode(s.payload(m))
		header.Set("Idempotency-Key", m.ID)
		if to.Secret != "" {
			mac := hmac.New(sha256.New, []byte(to.Secret))
			mac.Write(body)
			header.Set("X-CanaryGuard-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return "", &Error{Detail: "address is not valid", Final: true}
	}
	header.Set("Content-Type", "application/json")
	header.Set("User-Agent", "CanaryGuard")
	req.Header = header
	resp, err := s.client.Do(req)
	if err != nil {
		return "", connectionError(err, to.Secret)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, answerLimit))
	return judge(resp, answer, to)
}

func judge(resp *http.Response, answer []byte, to channel.Target) (string, error) {
	detail := fmt.Sprintf("HTTP %d", resp.StatusCode)
	retryAfter := time.Duration(0)
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		retryAfter = time.Duration(seconds) * time.Second
	}
	text := strings.TrimSpace(string(answer))
	if to.Kind == channel.Telegram {
		var reply struct {
			Description string `json:"description"`
			Parameters  struct {
				RetryAfter int `json:"retry_after"`
			} `json:"parameters"`
		}
		if json.Unmarshal(answer, &reply) == nil {
			text = reply.Description
			retryAfter = max(retryAfter, time.Duration(reply.Parameters.RetryAfter)*time.Second)
		}
	}
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if text != "" && !ok {
		detail += ": " + clean(text, to.Secret)
	}
	if ok {
		return detail, nil
	}
	final := resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests
	if resp.StatusCode/100 == 3 {
		detail = fmt.Sprintf("HTTP %d: redirects are not followed, use the final address", resp.StatusCode)
	}
	return "", &Error{Detail: detail, Final: final, RetryAfter: retryAfter}
}

// connectionError убирает из ошибки адрес запроса: в нём бывает токен бота.
func connectionError(err error, secret string) *Error {
	if errors.Is(err, errPrivate) {
		return &Error{Detail: errPrivate.Error(), Final: true}
	}
	if u, ok := errors.AsType[*url.Error](err); ok {
		err = u.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Detail: fmt.Sprintf("no answer in %v", timeLimit)}
	}
	return &Error{Detail: clean(err.Error(), secret)}
}

func clean(text, secret string) string {
	if secret != "" {
		text = strings.ReplaceAll(text, secret, "***")
	}
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "")
	if r := []rune(text); len(r) > detailLimit {
		text = string(r[:detailLimit]) + "..."
	}
	return text
}

func encode(v any) []byte {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	_ = e.Encode(v) // здесь только строки, числа и время
	return bytes.TrimSpace(out.Bytes())
}

var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
