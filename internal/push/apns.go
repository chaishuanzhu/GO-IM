package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// APNsConfig Apple Push Notification service (token auth)。
type APNsConfig struct {
	KeyID      string
	TeamID     string
	Topic      string // bundle id
	P8         []byte // .p8 PEM
	Production bool
}

// APNsSender HTTP/2 APNs。
type APNsSender struct {
	cfg    APNsConfig
	key    *ecdsa.PrivateKey
	client *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time
}

// NewAPNsSender 创建；缺凭证返回 error。
func NewAPNsSender(cfg APNsConfig) (*APNsSender, error) {
	if cfg.KeyID == "" || cfg.TeamID == "" || cfg.Topic == "" || len(cfg.P8) == 0 {
		return nil, fmt.Errorf("apns: incomplete config")
	}
	block, _ := pem.Decode(cfg.P8)
	if block == nil {
		// 有的 p8 文件没有 PEM headers
		raw := cfg.P8
		if !bytes.Contains(raw, []byte("BEGIN")) {
			raw = []byte("-----BEGIN PRIVATE KEY-----\n" + string(bytes.TrimSpace(cfg.P8)) + "\n-----END PRIVATE KEY-----")
		}
		block, _ = pem.Decode(raw)
	}
	if block == nil {
		return nil, fmt.Errorf("apns: invalid p8")
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("apns parse key: %w", err)
	}
	key, ok := keyAny.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("apns: not ecdsa key")
	}
	return &APNsSender{
		cfg:    cfg,
		key:    key,
		client: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// LoadAPNsKey 从 GOIM_APNS_P8 或 GOIM_APNS_P8_FILE 读取。
func LoadAPNsKey() []byte {
	if v := strings.TrimSpace(os.Getenv("GOIM_APNS_P8")); v != "" {
		return []byte(v)
	}
	if path := strings.TrimSpace(os.Getenv("GOIM_APNS_P8_FILE")); path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			return b
		}
	}
	return nil
}

// Provider 实现 Sender。
func (s *APNsSender) Provider() string { return ProviderAPNs }

func (s *APNsSender) bearer() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.exp.Add(-30*time.Second)) {
		return s.token, nil
	}
	now := time.Now()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": s.cfg.TeamID,
		"iat": now.Unix(),
	})
	tok.Header["kid"] = s.cfg.KeyID
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return "", err
	}
	s.token = signed
	s.exp = now.Add(50 * time.Minute)
	return s.token, nil
}

func (s *APNsSender) host() string {
	if s.cfg.Production {
		return "https://api.push.apple.com"
	}
	return "https://api.sandbox.push.apple.com"
}

// Send 实现 Sender。
func (s *APNsSender) Send(ctx context.Context, deviceToken string, n Notification) SendResult {
	bearer, err := s.bearer()
	if err != nil {
		return SendResult{Err: err}
	}
	payload := map[string]any{
		"aps": map[string]any{
			"alert": map[string]string{
				"title": n.Title,
				"body":  n.Body,
			},
			"sound": "default",
		},
	}
	for k, v := range n.Data {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s/3/device/%s", s.host(), deviceToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return SendResult{Err: err}
	}
	req.Header.Set("authorization", "bearer "+bearer)
	req.Header.Set("apns-topic", s.cfg.Topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("content-type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return SendResult{Err: err}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 == 2 {
		return SendResult{}
	}
	unreg := res.StatusCode == 410 || strings.Contains(string(body), "BadDeviceToken") ||
		strings.Contains(string(body), "Unregistered")
	return SendResult{Unregistered: unreg, Err: fmt.Errorf("apns %d: %s", res.StatusCode, truncate(body, 200))}
}
