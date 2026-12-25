package notify

import (
	"bytes"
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
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FCMAPI is the base address of FCM HTTP v1.
const FCMAPI = "https://fcm.googleapis.com"

// FCMScope is the OAuth scope that allows sending.
const FCMScope = "https://www.googleapis.com/auth/firebase.messaging"

// GoogleTokenURL is used when the credentials file names none.
const GoogleTokenURL = "https://oauth2.googleapis.com/token"

// Android notification channels the app creates.
const (
	ChannelCritical = "critical"
	ChannelDefault  = "default"
)

// ServiceAccount holds the fields of a Google service account key file
// that signing needs.
type ServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
	key         *rsa.PrivateKey
}

// LoadServiceAccount reads and checks a service account key file.
func LoadServiceAccount(path string) (ServiceAccount, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ServiceAccount{}, err
	}
	return ParseServiceAccount(raw)
}

// ParseServiceAccount checks a service account key file.
func ParseServiceAccount(raw []byte) (ServiceAccount, error) {
	var sa ServiceAccount
	if err := json.Unmarshal(raw, &sa); err != nil {
		return ServiceAccount{}, errors.New("file kredensial FCM bukan JSON service account")
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return ServiceAccount{}, errors.New("file kredensial FCM tidak berisi client_email dan private_key")
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return ServiceAccount{}, errors.New("private_key di file kredensial FCM bukan PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if k1, err1 := x509.ParsePKCS1PrivateKey(block.Bytes); err1 == nil {
			k = k1
		} else {
			return ServiceAccount{}, errors.New("private_key di file kredensial FCM tidak terbaca")
		}
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return ServiceAccount{}, errors.New("private_key di file kredensial FCM bukan RSA")
	}
	sa.key = rk
	if sa.TokenURI == "" {
		sa.TokenURI = GoogleTokenURL
	}
	return sa, nil
}

// PushMessage is one notification for one phone.
type PushMessage struct {
	Title string
	Body  string
	// Critical uses the critical channel and high priority.
	Critical bool
	// Tag makes a later message about the same alert replace the earlier
	// one in the phone's notification shade.
	Tag string
	// Data is read by the app when the notification is tapped.
	Data map[string]string
}

// QuotaWait is the shortest wait after FCM answers QUOTA_EXCEEDED.
const QuotaWait = time.Minute

// ErrUnregistered means FCM no longer knows the phone token: the app was
// removed or its data cleared. The token must be dropped.
var ErrUnregistered = errors.New("token FCM tidak terdaftar")

// PermanentError is a failure that retrying will not fix.
type PermanentError struct{ Msg string }

func (e *PermanentError) Error() string { return e.Msg }

// FCM sends notifications through FCM HTTP v1 as a service account.
type FCM struct {
	ProjectID string
	Account   ServiceAccount
	// BaseURL defaults to FCMAPI; tests point it at a fake server.
	BaseURL string
	HTTP    *http.Client
	Now     func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (f *FCM) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *FCM) client() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return http.DefaultClient
}

// AccessToken returns a cached OAuth token, fetching a new one shortly
// before the old one expires.
func (f *FCM) AccessToken(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && f.now().Before(f.expires.Add(-5*time.Minute)) {
		return f.token, nil
	}
	tok, exp, err := f.fetchToken(ctx)
	if err != nil {
		return "", err
	}
	f.token, f.expires = tok, exp
	return tok, nil
}

func (f *FCM) dropToken() {
	f.mu.Lock()
	f.token = ""
	f.mu.Unlock()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// assertion builds the signed JWT that is exchanged for an access token.
func (f *FCM) assertion(now time.Time) (string, error) {
	header := b64([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{
		"iss":   f.Account.ClientEmail,
		"scope": FCMScope,
		"aud":   f.Account.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	signing := header + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.Account.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

func (f *FCM) fetchToken(ctx context.Context) (string, time.Time, error) {
	if f.Account.key == nil {
		return "", time.Time{}, errors.New("kredensial FCM belum dibaca")
	}
	now := f.now()
	jwt, err := f.assertion(now)
	if err != nil {
		return "", time.Time{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {jwt}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.Account.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.client().Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token OAuth FCM: %w", unwrapURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var r struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	json.Unmarshal(raw, &r)
	if resp.StatusCode != http.StatusOK || r.AccessToken == "" {
		msg := r.Error
		if r.Description != "" {
			msg += ": " + r.Description
		}
		return "", time.Time{}, fmt.Errorf("token OAuth FCM: HTTP %d %s", resp.StatusCode, strings.TrimSpace(msg))
	}
	if r.ExpiresIn <= 0 {
		r.ExpiresIn = 3600
	}
	return r.AccessToken, now.Add(time.Duration(r.ExpiresIn) * time.Second), nil
}

// Send delivers m to the phone with token, the Firebase Installation ID
// (FID) the app registered; FCM deprecated registration tokens for it. It returns ErrUnregistered when
// the token is gone, a *PermanentError when retrying cannot help, and a
// *RetryAfterError when FCM asks to wait.
func (f *FCM) Send(ctx context.Context, token string, m PushMessage) error {
	access, err := f.AccessToken(ctx)
	if err != nil {
		return err
	}
	channel, priority := ChannelDefault, "NORMAL"
	if m.Critical {
		channel, priority = ChannelCritical, "HIGH"
	}
	notification := map[string]any{"channel_id": channel}
	if m.Tag != "" {
		notification["tag"] = m.Tag
	}
	data := m.Data
	if data == nil {
		data = map[string]string{}
	}
	body, _ := json.Marshal(map[string]any{"message": map[string]any{
		"fid":          token,
		"notification": map[string]string{"title": m.Title, "body": m.Body},
		"data":         data,
		"android": map[string]any{
			"priority":     priority,
			"ttl":          "86400s",
			"notification": notification,
		},
	}})
	base := f.BaseURL
	if base == "" {
		base = FCMAPI
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/projects/"+url.PathEscape(f.ProjectID)+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := f.client().Do(req)
	if err != nil {
		return fmt.Errorf("fcm: %w", unwrapURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return f.sendError(resp, raw)
}

func (f *FCM) sendError(resp *http.Response, raw []byte) error {
	var r struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				Type      string `json:"@type"`
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	json.Unmarshal(raw, &r)
	code := r.Error.Status
	for _, d := range r.Error.Details {
		if strings.HasSuffix(d.Type, "google.firebase.fcm.v1.FcmError") && d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	msg := fmt.Sprintf("fcm: HTTP %d %s", resp.StatusCode, code)
	if r.Error.Message != "" {
		msg += ": " + r.Error.Message
	}
	switch {
	case code == "UNREGISTERED" || resp.StatusCode == http.StatusNotFound:
		return ErrUnregistered
	case resp.StatusCode == http.StatusUnauthorized:
		f.dropToken() // the next try fetches a fresh access token
		return errors.New(msg)
	case code == "INVALID_ARGUMENT" || code == "SENDER_ID_MISMATCH":
		return &PermanentError{Msg: msg}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		var after time.Duration
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			after = time.Duration(s) * time.Second
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			after = max(after, QuotaWait) // FCM asks for at least a minute
		}
		if after > 0 {
			return &RetryAfterError{After: after, Msg: msg}
		}
	}
	return errors.New(msg)
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
