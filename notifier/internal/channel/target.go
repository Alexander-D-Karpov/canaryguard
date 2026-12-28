// Package channel хранит каналы: куда и после скольких неудач сообщать.
package channel

import (
	"fmt"
	"net/url"
	"regexp"

	"go.akarpov.ru/canaryguard/common/errs"
)

type Kind string

const (
	Telegram Kind = "telegram"
	Slack    Kind = "slack"
	Webhook  Kind = "webhook"
)

type Target struct {
	Kind Kind
	// Address это чат в Telegram или адрес webhook. У Slack пуст.
	Address string
	// Secret это токен бота, адрес Slack или ключ подписи. Наружу не отдаём.
	Secret string
}

var (
	botToken = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)
	chatID   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{3,63})$`)
)

const (
	maxURL    = 2000
	maxSecret = 1000
)

func (t Target) check() error {
	switch t.Kind {
	case Telegram:
		if !botToken.MatchString(t.Secret) {
			return fmt.Errorf("bot token must look like 123456789:AbC, take it from @BotFather: %w", errs.Invalid)
		}
		if !chatID.MatchString(t.Address) {
			return fmt.Errorf("chat id must be a number or @channel: %w", errs.Invalid)
		}
		return nil
	case Slack:
		return checkURL("Slack webhook URL", t.Secret)
	case Webhook:
		if len(t.Secret) > maxSecret {
			return fmt.Errorf("signing key is longer than %d characters: %w", maxSecret, errs.Invalid)
		}
		return checkURL("webhook URL", t.Address)
	default:
		return fmt.Errorf("channel needs a target, telegram, slack or webhook: %w", errs.Invalid)
	}
}

func checkURL(what, raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil, len(raw) > maxURL, u.Host == "", u.Scheme != "https" && u.Scheme != "http":
		return fmt.Errorf("%s must be an http or https address: %w", what, errs.Invalid)
	case u.User != nil:
		return fmt.Errorf("%s must not contain a login: %w", what, errs.Invalid)
	}
	return nil
}
