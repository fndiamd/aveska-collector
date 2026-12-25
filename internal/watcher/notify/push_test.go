package notify

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fndiamd/aveska-collector/internal/contracttest"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

// fakeFCM is the OAuth token endpoint and the FCM send endpoint.
type fakeFCM struct {
	mu        sync.Mutex
	key       *rsa.PublicKey
	tokens    int
	sends     []fcmSend
	answers   []fcmAnswer // used in order, then 200
	accessTok string
}

type fcmSend struct {
	Path, Auth string
	Message    struct {
		Token        string            `json:"token"`
		Notification map[string]string `json:"notification"`
		Data         map[string]string `json:"data"`
		Android      struct {
			Priority     string            `json:"priority"`
			TTL          string            `json:"ttl"`
			Notification map[string]string `json:"notification"`
		} `json:"android"`
	} `json:"message"`
}

type fcmAnswer struct {
	status     int
	body       string
	retryAfter string
}

func (f *fakeFCM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/token" {
		r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || !f.verify(r.Form.Get("assertion")) {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`)
			return
		}
		f.tokens++
		f.accessTok = fmt.Sprintf("ya29.access-%d", f.tokens)
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":3599,"token_type":"Bearer"}`, f.accessTok)
		return
	}
	var s fcmSend
	s.Path, s.Auth = r.URL.Path, r.Header.Get("Authorization")
	json.NewDecoder(r.Body).Decode(&s)
	f.sends = append(f.sends, s)
	if len(f.answers) > 0 {
		a := f.answers[0]
		f.answers = f.answers[1:]
		if a.retryAfter != "" {
			w.Header().Set("Retry-After", a.retryAfter)
		}
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
		return
	}
	io.WriteString(w, `{"name":"projects/aveska-test/messages/1"}`)
}

// verify checks the JWT signature and claims like Google does.
func (f *fakeFCM) verify(jwt string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(f.key, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c map[string]any
	json.Unmarshal(raw, &c)
	return c["iss"] == "watcher@aveska-test.iam.gserviceaccount.com" && c["scope"] == FCMScope &&
		strings.HasSuffix(c["aud"].(string), "/token") && c["exp"].(float64)-c["iat"].(float64) == 3600
}

func (f *fakeFCM) answer(a ...fcmAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, a...)
}

func (f *fakeFCM) sent() []fcmSend {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fcmSend(nil), f.sends...)
}

func serviceAccountJSON(t *testing.T, tokenURI string) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	raw, _ := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "aveska-test",
		"client_email": "watcher@aveska-test.iam.gserviceaccount.com",
		"private_key":  string(pemKey),
		"token_uri":    tokenURI,
	})
	return raw, k
}

func newFCM(t *testing.T, now func() time.Time) (*FCM, *fakeFCM) {
	t.Helper()
	f := &fakeFCM{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	raw, k := serviceAccountJSON(t, srv.URL+"/token")
	f.key = &k.PublicKey
	sa, err := ParseServiceAccount(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &FCM{ProjectID: "aveska-test", Account: sa, BaseURL: srv.URL, Now: now}, f
}

func TestParseServiceAccountRejectsBadFiles(t *testing.T) {
	for _, raw := range []string{
		`not json`,
		`{"client_email":"a@b"}`,
		`{"client_email":"a@b","private_key":"no pem"}`,
		`{"client_email":"a@b","private_key":"-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"}`,
	} {
		if _, err := ParseServiceAccount([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	raw, _ := serviceAccountJSON(t, "")
	var m map[string]string
	json.Unmarshal(raw, &m)
	delete(m, "token_uri")
	raw, _ = json.Marshal(m)
	sa, err := ParseServiceAccount(raw)
	if err != nil || sa.TokenURI != GoogleTokenURL {
		t.Errorf("token_uri default = %q, %v", sa.TokenURI, err)
	}
}

func TestFCMSendBuildsMessageAndCachesToken(t *testing.T) {
	c := &clock{time.Unix(1_800_000_000, 0)}
	fcm, f := newFCM(t, c.now)
	ctx := context.Background()
	m := PushMessage{Title: "[KRITIS] VPS db-prod-1 mati", Body: "Sejak 10:00", Critical: true, Tag: "al7",
		Data: map[string]string{"alertId": "al7", "targetType": "server", "targetId": "s1", "level": "critical"}}
	if err := fcm.Send(ctx, "phone-token-1", m); err != nil {
		t.Fatal(err)
	}
	if err := fcm.Send(ctx, "phone-token-1", PushMessage{Title: "[PULIH] x"}); err != nil {
		t.Fatal(err)
	}
	got := f.sent()
	if len(got) != 2 || f.tokens != 1 {
		t.Fatalf("sends = %d, tokens fetched = %d", len(got), f.tokens)
	}
	s := got[0]
	if s.Path != "/v1/projects/aveska-test/messages:send" || s.Auth != "Bearer ya29.access-1" {
		t.Errorf("path/auth = %q %q", s.Path, s.Auth)
	}
	if s.Message.Token != "phone-token-1" || s.Message.Notification["title"] != m.Title || s.Message.Notification["body"] != "Sejak 10:00" {
		t.Errorf("message = %+v", s.Message)
	}
	if s.Message.Android.Priority != "HIGH" || s.Message.Android.Notification["channel_id"] != "critical" ||
		s.Message.Android.Notification["tag"] != "al7" || s.Message.Android.TTL != "86400s" {
		t.Errorf("android = %+v", s.Message.Android)
	}
	if s.Message.Data["targetId"] != "s1" {
		t.Errorf("data = %v", s.Message.Data)
	}
	if a := got[1].Message.Android; a.Priority != "NORMAL" || a.Notification["channel_id"] != "default" {
		t.Errorf("non-critical android = %+v", a)
	}
	// The token is renewed shortly before it expires.
	c.t = c.t.Add(56 * time.Minute)
	fcm.Send(ctx, "phone-token-1", PushMessage{Title: "x"})
	if f.tokens != 2 {
		t.Errorf("token not renewed: fetched %d", f.tokens)
	}
}

func TestFCMErrors(t *testing.T) {
	fcm, f := newFCM(t, nil)
	ctx := context.Background()
	f.answer(fcmAnswer{status: 404, body: `{"error":{"code":404,"status":"NOT_FOUND","message":"Requested entity was not found.","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`})
	if err := fcm.Send(ctx, "t", PushMessage{}); !errors.Is(err, ErrUnregistered) {
		t.Errorf("404 = %v", err)
	}
	f.answer(fcmAnswer{status: 400, body: `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"The registration token is not a valid FCM registration token","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`})
	var perm *PermanentError
	if err := fcm.Send(ctx, "t", PushMessage{}); !errors.As(err, &perm) {
		t.Errorf("400 = %v", err)
	}
	f.answer(fcmAnswer{status: 403, body: `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`})
	if err := fcm.Send(ctx, "t", PushMessage{}); !errors.As(err, &perm) {
		t.Errorf("sender mismatch = %v", err)
	}
	f.answer(fcmAnswer{status: 429, body: `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"QUOTA_EXCEEDED"}]}}`, retryAfter: "5"})
	var ra *RetryAfterError
	if err := fcm.Send(ctx, "t", PushMessage{}); !errors.As(err, &ra) || ra.After != QuotaWait {
		t.Errorf("429 = %#v", err)
	}
	f.answer(fcmAnswer{status: 503, body: `{"error":{"code":503,"status":"UNAVAILABLE"}}`, retryAfter: "90"})
	if err := fcm.Send(ctx, "t", PushMessage{}); !errors.As(err, &ra) || ra.After != 90*time.Second {
		t.Errorf("503 = %#v", err)
	}
	// 401 drops the cached access token so the next send fetches one.
	f.answer(fcmAnswer{status: 401, body: `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`})
	if err := fcm.Send(ctx, "t", PushMessage{}); err == nil || errors.As(err, &perm) {
		t.Errorf("401 = %v", err)
	}
	before := f.tokens
	fcm.Send(ctx, "t", PushMessage{})
	if f.tokens != before+1 {
		t.Error("access token not refreshed after 401")
	}
}

func TestFCMBadCredentialsFail(t *testing.T) {
	fcm, f := newFCM(t, nil)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	f.key = &other.PublicKey // Google no longer accepts this key
	err := fcm.Send(context.Background(), "t", PushMessage{})
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v", err)
	}
	if len(f.sent()) != 0 {
		t.Error("sent without a token")
	}
}

// pairDevice adds a phone, with a push token unless tok is empty.
func pairDevice(t *testing.T, st *watchdb.Store, name, tok string, now int64) int64 {
	t.Helper()
	ctx := context.Background()
	code := sha256.Sum256([]byte(name))
	if err := st.SetPairCode(ctx, code[:], now+600); err != nil {
		t.Fatal(err)
	}
	th := sha256.Sum256([]byte("dev-" + name))
	id, err := st.Pair(ctx, code[:], name, th[:], now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		st.SetPushToken(ctx, id, &tok)
	}
	return id
}

func fireAlert(t *testing.T, st *watchdb.Store, c watchdb.Change) int64 {
	t.Helper()
	id, err := st.Apply(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func serverDown(now int64, telegram string) watchdb.Change {
	return watchdb.Change{
		Alert: watchdb.Alert{Rule: "server_down", Severity: "critical", TargetType: "server", TargetID: "s1",
			Status: watchdb.StatusFiring, Title: "VPS db-prod-1 mati", StartedAt: &now, NotifiedAt: &now},
		Message: "[KRITIS] VPS db-prod-1 mati\nTidak ada kabar sejak 10:00.", Level: "critical",
		Now: now, Push: true, Telegram: telegram,
	}
}

func TestPushDispatcherSendsToEveryPhoneInOrder(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := &clock{time.Unix(1_800_000_000, 0)}
	fcm, f := newFCM(t, c.now)
	pairDevice(t, st, "HP A", "tok-a", c.t.Unix())
	pairDevice(t, st, "HP B", "tok-b", c.t.Unix())
	pairDevice(t, st, "HP tanpa push", "", c.t.Unix())
	alertID := fireAlert(t, st, serverDown(c.t.Unix(), watchdb.TelegramSend))
	st.Apply(ctx, watchdb.Change{Alert: watchdb.Alert{ID: alertID, Severity: "critical", Status: watchdb.StatusResolved, Title: "x"},
		Message: "[PULIH] VPS db-prod-1 hidup lagi.", Level: "resolved", Now: c.t.Unix(), Push: true})

	d := NewPushDispatcher(st, fcm, c.now, quiet, nil)
	// HP A fails the first message once; its recovery must wait behind it.
	f.answer(fcmAnswer{status: 503, body: `{"error":{"status":"UNAVAILABLE"}}`})
	if err := d.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	got := f.sent()
	if len(got) != 3 || got[0].Message.Token != "tok-a" || got[1].Message.Token != "tok-b" || got[2].Message.Token != "tok-b" {
		t.Fatalf("first flush sent %d: %+v", len(got), got)
	}
	if got[1].Message.Data["alertId"] != fmt.Sprintf("al%d", alertID) || got[1].Message.Data["targetType"] != "server" ||
		got[1].Message.Data["targetId"] != "s1" || got[1].Message.Notification["body"] != "Tidak ada kabar sejak 10:00." {
		t.Errorf("payload = %+v", got[1].Message)
	}
	if got[2].Message.Android.Notification["tag"] != got[1].Message.Android.Notification["tag"] {
		t.Error("recovery must replace the alert notification")
	}
	c.t = c.t.Add(RetryFirst)
	d.Flush(ctx)
	got = f.sent()
	if len(got) != 5 || got[3].Message.Token != "tok-a" || !strings.HasPrefix(got[3].Message.Notification["title"], "[KRITIS]") ||
		!strings.HasPrefix(got[4].Message.Notification["title"], "[PULIH]") {
		t.Fatalf("after retry: %+v", got)
	}
	d.Flush(ctx)
	if len(f.sent()) != 5 {
		t.Error("resent")
	}
}

func TestPushDropsUnregisteredToken(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := &clock{time.Unix(1_800_000_000, 0)}
	fcm, f := newFCM(t, c.now)
	id := pairDevice(t, st, "HP A", "tok-a", c.t.Unix())
	fireAlert(t, st, serverDown(c.t.Unix(), watchdb.TelegramSend))
	fireAlert(t, st, watchdb.Change{Alert: watchdb.Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: "s1", Status: watchdb.StatusFiring, Title: "Disk"},
		Message: "[PERINGATAN] Disk", Level: "warning", Now: c.t.Unix(), Push: true})
	f.answer(fcmAnswer{status: 404, body: `{"error":{"status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`})
	d := NewPushDispatcher(st, fcm, c.now, quiet, nil)
	d.Flush(ctx)
	devs, _ := st.Devices(ctx)
	if len(devs) != 1 || devs[0].ID != id || devs[0].PushToken != nil {
		t.Fatalf("token kept: %+v", devs)
	}
	if len(f.sent()) != 1 {
		t.Errorf("kept sending to a dead token: %d", len(f.sent()))
	}
	stats, _ := st.Pushes(ctx, 0)
	if stats.Waiting != 0 || stats.Failed != 2 {
		t.Errorf("stats = %+v", stats)
	}
}

func TestPushWithoutFCMOrTokenFails(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	id := pairDevice(t, st, "HP A", "tok-a", now.Unix())
	fireAlert(t, st, serverDown(now.Unix(), watchdb.TelegramSend))
	st.SetPushToken(ctx, id, nil) // turned off after the message was queued
	fcm, f := newFCM(t, nil)
	clk := func() time.Time { return now }
	NewPushDispatcher(st, fcm, clk, quiet, nil).Flush(ctx)
	if len(f.sent()) != 0 {
		t.Error("sent to a phone that turned push off")
	}
	tok := "tok-a"
	st.SetPushToken(ctx, id, &tok)
	fireAlert(t, st, watchdb.Change{Alert: watchdb.Alert{Rule: "disk_high", Severity: "warning", TargetType: "server", TargetID: "s1", Status: watchdb.StatusFiring, Title: "Disk"},
		Message: "[PERINGATAN] Disk", Level: "warning", Now: now.Unix(), Push: true})
	NewPushDispatcher(st, nil, clk, quiet, nil).Flush(ctx)
	stats, _ := st.Pushes(ctx, 0)
	if stats.Waiting != 0 || stats.Failed != 2 || stats.LastError != "FCM belum diatur" {
		t.Errorf("stats = %+v", stats)
	}
}

func TestTelegramFallbackWaitsForPush(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := &clock{time.Unix(1_800_000_000, 0)}
	fcm, f := newFCM(t, c.now)
	tg, ft := newTelegram(t)
	pairDevice(t, st, "HP A", "tok-a", c.t.Unix())
	tgd := NewDispatcher(st, tg, c.now, quiet)
	pd := NewPushDispatcher(st, fcm, c.now, quiet, tgd.Wake)

	// Push delivers: Telegram stays silent.
	fireAlert(t, st, serverDown(c.t.Unix(), watchdb.TelegramFallback))
	tgd.Flush(ctx)
	if len(ft.sent()) != 0 {
		t.Fatal("fallback sent before push was tried")
	}
	pd.Flush(ctx)
	tgd.Flush(ctx)
	if len(ft.sent()) != 0 || len(f.sent()) != 1 {
		t.Fatalf("telegram %d, push %d", len(ft.sent()), len(f.sent()))
	}

	// Push keeps failing: Telegram sends after FallbackAfter.
	f.answer(fcmAnswer{status: 503, body: `{}`}, fcmAnswer{status: 503, body: `{}`}, fcmAnswer{status: 503, body: `{}`})
	fireAlert(t, st, watchdb.Change{Alert: watchdb.Alert{Rule: "app_down", Severity: "critical", TargetType: "app", TargetID: "a1", Status: watchdb.StatusFiring, Title: "App mati"},
		Message: "[KRITIS] App mati", Level: "critical", Now: c.t.Unix(), Push: true, Telegram: watchdb.TelegramFallback})
	pd.Flush(ctx)
	c.t = c.t.Add(FallbackAfter - time.Second)
	tgd.Flush(ctx)
	if len(ft.sent()) != 0 {
		t.Fatal("fallback sent too early")
	}
	c.t = c.t.Add(time.Second)
	tgd.Flush(ctx)
	if got := ft.sent(); len(got) != 1 || got[0] != "[KRITIS] App mati" {
		t.Fatalf("telegram = %q", got)
	}

	// No phone has push: Telegram sends at once.
	st2 := openStore(t)
	tgd2 := NewDispatcher(st2, tg, c.now, quiet)
	fireAlert(t, st2, serverDown(c.t.Unix(), watchdb.TelegramFallback))
	tgd2.Flush(ctx)
	if len(ft.sent()) != 2 {
		t.Fatal("fallback waited although no phone can get push")
	}
}

func TestTestNotificationOnlyForAskingPhone(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	fcm, f := newFCM(t, nil)
	a := pairDevice(t, st, "HP A", "tok-a", now.Unix())
	pairDevice(t, st, "HP B", "tok-b", now.Unix())
	if err := st.EnqueueTest(ctx, "[TES] Notifikasi uji dari HP A.", now.Unix(), false, []int64{a}); err != nil {
		t.Fatal(err)
	}
	clk := func() time.Time { return now }
	NewPushDispatcher(st, fcm, clk, quiet, nil).Flush(ctx)
	got := f.sent()
	if len(got) != 1 || got[0].Message.Token != "tok-a" || got[0].Message.Data["level"] != "test" || got[0].Message.Data["alertId"] != "" {
		t.Fatalf("sent = %+v", got)
	}
	tg, ft := newTelegram(t)
	NewDispatcher(st, tg, clk, quiet).Flush(ctx)
	if len(ft.sent()) != 0 {
		t.Error("test without Telegram went to Telegram")
	}
}

func TestPushSummaryOpensAlertList(t *testing.T) {
	id := int64(4)
	m := Push(watchdb.PushDelivery{Text: "[RINGKASAN] 2 alert masih aktif:\n- a\n- b", Level: "summary", AlertID: &id})
	if m.Title != "[RINGKASAN] 2 alert masih aktif:" || m.Body != "- a\n- b" || m.Tag != "" || m.Data["alertId"] != "" || m.Data["level"] != "summary" {
		t.Errorf("summary = %+v", m)
	}
}

func TestFCMBodyMatchesContract(t *testing.T) {
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			io.WriteString(w, `{"access_token":"x","expires_in":3600}`)
			return
		}
		raw, _ = io.ReadAll(r.Body)
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	saRaw, _ := serviceAccountJSON(t, srv.URL+"/token")
	sa, _ := ParseServiceAccount(saRaw)
	fcm := &FCM{ProjectID: "p", Account: sa, BaseURL: srv.URL}
	id := int64(12)
	m := Push(watchdb.PushDelivery{Text: "[KRITIS] VPS db-prod-1 tidak mengirim kabar\nKabar terakhir 10:02 WIB.", Level: "critical",
		AlertID: &id, TargetType: "server", TargetID: "s1"})
	if err := fcm.Send(context.Background(), "TOKEN-FCM-HP", m); err != nil {
		t.Fatal(err)
	}
	contracttest.AssertShape(t, raw, "push.json")
}
