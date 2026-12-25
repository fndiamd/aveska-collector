// Package notify delivers queued alert messages to Telegram and, through
// FCM, to the paired phones. Each channel keeps its own retries.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TelegramAPI is the Bot API base address.
const TelegramAPI = "https://api.telegram.org"

// Timeout bounds one Telegram request.
const Timeout = 10 * time.Second

// Telegram sends messages to one chat through the Bot API.
type Telegram struct {
	// BaseURL defaults to TelegramAPI; tests point it at a fake server.
	BaseURL string
	Token   string
	ChatID  string
	HTTP    *http.Client
}

// RetryAfterError is returned when Telegram asks to slow down.
type RetryAfterError struct {
	After time.Duration
	Msg   string
}

func (e *RetryAfterError) Error() string { return e.Msg }

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// Send posts text as a plain message, so no character needs escaping.
func (t *Telegram) Send(ctx context.Context, text string) error {
	body, _ := json.Marshal(map[string]any{"chat_id": t.ChatID, "text": text})
	_, err := t.call(ctx, "sendMessage", body)
	return err
}

// BotName checks the token with getMe and returns the bot username.
func (t *Telegram) BotName(ctx context.Context) (string, error) {
	res, err := t.call(ctx, "getMe", []byte("{}"))
	if err != nil {
		return "", err
	}
	var me struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(res, &me); err != nil {
		return "", err
	}
	return me.Username, nil
}

func (t *Telegram) call(ctx context.Context, method string, body []byte) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	base := t.BaseURL
	if base == "" {
		base = TelegramAPI
	}
	client := t.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+t.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, t.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// url.Error carries the request URL, which holds the bot token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = fmt.Errorf("telegram %s: %w", method, ue.Err)
		}
		return nil, t.redact(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, t.redact(err)
	}
	var r apiResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("telegram %s: HTTP %d, jawaban bukan JSON", method, resp.StatusCode)
	}
	if !r.OK {
		msg := t.redact(fmt.Errorf("telegram %s: HTTP %d: %s", method, resp.StatusCode, r.Description)).Error()
		if r.Parameters.RetryAfter > 0 {
			return nil, &RetryAfterError{After: time.Duration(r.Parameters.RetryAfter) * time.Second, Msg: msg}
		}
		return nil, errors.New(msg)
	}
	return r.Result, nil
}

// redact removes the bot token from an error.
func (t *Telegram) redact(err error) error {
	if err == nil || t.Token == "" || !strings.Contains(err.Error(), t.Token) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), t.Token, "<token>"))
}
