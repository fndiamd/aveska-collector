package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const botToken = "123456:SECRET-bot-token"

type fakeTelegram struct {
	mu       sync.Mutex
	texts    []string
	paths    []string
	failNext int
	status   int
	body     string
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.Path)
	var req struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	if f.failNext > 0 {
		f.failNext--
		w.WriteHeader(f.status)
		io.WriteString(w, f.body)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/getMe") {
		io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"aveska_bot"}}`)
		return
	}
	if req.ChatID != "42" {
		w.WriteHeader(400)
		io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
		return
	}
	f.texts = append(f.texts, req.Text)
	io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
}

// fail makes the next n requests answer status with body.
func (f *fakeTelegram) fail(n, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext, f.status, f.body = n, status, body
}

func (f *fakeTelegram) pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failNext
}

func (f *fakeTelegram) path(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[i]
}

func (f *fakeTelegram) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...)
}

func newTelegram(t *testing.T) (*Telegram, *fakeTelegram) {
	f := &fakeTelegram{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &Telegram{BaseURL: srv.URL, Token: botToken, ChatID: "42"}, f
}

func TestTelegramSend(t *testing.T) {
	tg, f := newTelegram(t)
	if err := tg.Send(context.Background(), "[KRITIS] VPS db-prod-1 tidak mengirim kabar"); err != nil {
		t.Fatal(err)
	}
	if got := f.sent(); len(got) != 1 || got[0] != "[KRITIS] VPS db-prod-1 tidak mengirim kabar" {
		t.Errorf("sent = %q", got)
	}
	if f.path(0) != "/bot"+botToken+"/sendMessage" {
		t.Errorf("path = %q", f.path(0))
	}
	name, err := tg.BotName(context.Background())
	if err != nil || name != "aveska_bot" {
		t.Errorf("BotName = %q, %v", name, err)
	}
}

func TestTelegramErrorsHideToken(t *testing.T) {
	tg, f := newTelegram(t)
	tg.ChatID = "7"
	err := tg.Send(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("err = %v", err)
	}
	f.fail(1, 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 17","parameters":{"retry_after":17}}`)
	tg.ChatID = "42"
	err = tg.Send(context.Background(), "x")
	var ra *RetryAfterError
	if !errors.As(err, &ra) || ra.After != 17*time.Second {
		t.Fatalf("err = %#v", err)
	}
	// A network error names the URL, which holds the token.
	tg.BaseURL = "http://127.0.0.1:1"
	err = tg.Send(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("token leaked or no error: %v", err)
	}
	tg2, f2 := newTelegram(t)
	f2.fail(1, 502, "<html>bad gateway "+botToken+"</html>")
	if err := tg2.Send(context.Background(), "x"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err = %v", err)
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func openStore(t *testing.T) *watchdb.Store {
	st, err := watchdb.Open(context.Background(), filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestDispatcherRetriesInOrder(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	tg, f := newTelegram(t)
	c := &clock{time.Unix(1_800_000_000, 0)}
	d := NewDispatcher(st, tg, c.now, quiet)
	st.Enqueue(ctx, "satu", c.t.Unix())
	st.Enqueue(ctx, "dua", c.t.Unix())

	f.fail(2, 500, `{"ok":false,"error_code":500,"description":"Internal Server Error"}`)
	if err := d.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.sent()) != 0 {
		t.Fatal("sent despite failure")
	}
	c.t = c.t.Add(29 * time.Second)
	d.Flush(ctx)
	if f.pending() != 1 {
		t.Fatalf("retried before backoff: failNext = %d", f.pending())
	}
	c.t = c.t.Add(time.Second) // 30s: second attempt fails, next wait 60s
	d.Flush(ctx)
	c.t = c.t.Add(59 * time.Second)
	d.Flush(ctx)
	if len(f.sent()) != 0 {
		t.Fatal("retried before second backoff")
	}
	c.t = c.t.Add(time.Second)
	d.Flush(ctx)
	if got := f.sent(); len(got) != 2 || got[0] != "satu" || got[1] != "dua" {
		t.Fatalf("sent = %q", got)
	}
	// Nothing is sent twice.
	d.Flush(ctx)
	if len(f.sent()) != 2 {
		t.Fatal("resent")
	}
}

func TestDispatcherHonoursRetryAfterAndGivesUp(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	tg, f := newTelegram(t)
	c := &clock{time.Unix(1_800_000_000, 0)}
	d := NewDispatcher(st, tg, c.now, quiet)
	st.Enqueue(ctx, "satu", c.t.Unix())
	f.fail(1, 429, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":120}}`)
	d.Flush(ctx)
	c.t = c.t.Add(119 * time.Second)
	d.Flush(ctx)
	if len(f.sent()) != 0 {
		t.Fatal("retry_after ignored")
	}
	c.t = c.t.Add(time.Second)
	d.Flush(ctx)
	if len(f.sent()) != 1 {
		t.Fatal("not sent after retry_after")
	}

	st.Enqueue(ctx, "basi", c.t.Unix())
	st.Enqueue(ctx, "baru", c.t.Add(GiveUpAfter).Unix())
	f.fail(1000, 500, `{"ok":false,"description":"down"}`)
	for i := 0; i < 200 && c.t.Before(time.Unix(1_800_000_000, 0).Add(GiveUpAfter+time.Hour)); i++ {
		d.Flush(ctx)
		c.t = c.t.Add(RetryMax)
	}
	f.fail(0, 0, "")
	d.Flush(ctx)
	if got := f.sent(); len(got) != 2 || got[1] != "baru" {
		t.Fatalf("sent = %q", got)
	}
	stats, _ := st.Outbox(ctx, 0)
	if stats.Failed != 1 || stats.Waiting != 0 || !strings.Contains(stats.LastError, "down") {
		t.Errorf("stats = %+v", stats)
	}
}

func TestDispatcherWithoutChannelDrops(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	d := NewDispatcher(st, nil, nil, quiet)
	st.Enqueue(ctx, "satu", time.Now().Unix())
	if err := d.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	stats, _ := st.Outbox(ctx, 0)
	if stats.Waiting != 0 || stats.Failed != 1 {
		t.Errorf("stats = %+v", stats)
	}
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, w := range want {
		if got := backoff(i); got != w {
			t.Errorf("backoff(%d) = %s, want %s", i, got, w)
		}
	}
}
