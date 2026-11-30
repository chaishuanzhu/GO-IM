package push

import (
	"bytes"
	"context"
	"crypto/rsa"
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

// FCMConfig FCM HTTP v1。
type FCMConfig struct {
	ProjectID       string
	CredentialsJSON []byte // 服务账号 JSON；也可由文件读入
}

// FCMSender 使用服务账号调 FCM HTTP v1。
type FCMSender struct {
	projectID string
	email     string
	key       *rsa.PrivateKey
	client    *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time
}

// NewFCMSender 从服务账号 JSON 创建；credentials 为空返回 nil。
func NewFCMSender(cfg FCMConfig) (*FCMSender, error) {
	raw := cfg.CredentialsJSON
	if len(raw) == 0 {
		return nil, fmt.Errorf("fcm: empty credentials")
	}
	var sa struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		ProjectID   string `json:"project_id"`
	}
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, fmt.Errorf("fcm credentials: %w", err)
	}
	project := cfg.ProjectID
	if project == "" {
		project = sa.ProjectID
	}
	if project == "" || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, fmt.Errorf("fcm credentials missing fields")
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, fmt.Errorf("fcm: invalid private key pem")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("fcm parse key: %w", err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("fcm: not rsa key")
	}
	return &FCMSender{
		projectID: project,
		email:     sa.ClientEmail,
		key:       rsaKey,
		client:    &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// LoadFCMCredentials 从环境变量 GOIM_FCM_CREDENTIALS（JSON 文本）或 GOIM_FCM_CREDENTIALS_FILE 读入。
func LoadFCMCredentials() []byte {
	if v := strings.TrimSpace(os.Getenv("GOIM_FCM_CREDENTIALS")); v != "" {
		return []byte(v)
	}
	if path := strings.TrimSpace(os.Getenv("GOIM_FCM_CREDENTIALS_FILE")); path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			return b
		}
	}
	return nil
}

// Provider 实现 Sender。
func (s *FCMSender) Provider() string { return ProviderFCM }

func (s *FCMSender) accessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.exp.Add(-30*time.Second)) {
		return s.token, nil
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"iss":   s.email,
		"sub":   s.email,
		"aud":   "https://oauth2.googleapis.com/token",
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
		"scope": "https://www.googleapis.com/auth/firebase.messaging",
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return "", err
	}
	form := "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer&assertion=" + signed
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 != 2 {
		return "", fmt.Errorf("fcm oauth %d: %s", res.StatusCode, truncate(body, 200))
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	s.token = out.AccessToken
	s.exp = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return s.token, nil
}

// Send 实现 Sender。
func (s *FCMSender) Send(ctx context.Context, deviceToken string, n Notification) SendResult {
	token, err := s.accessToken(ctx)
	if err != nil {
		return SendResult{Err: err}
	}
	msg := map[string]any{
		"message": map[string]any{
			"token": deviceToken,
			"notification": map[string]string{
				"title": n.Title,
				"body":  n.Body,
			},
			"data": n.Data,
			// FCM HTTP v1 要求 AndroidMessagePriority 枚举为大写 HIGH / NORMAL。
			"android": map[string]any{
				"priority": "HIGH",
			},
		},
	}
	raw, _ := json.Marshal(msg)
	url := fmt.Sprintf("https://fcm.googleapis.com/v1/projects/%s/messages:send", s.projectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return SendResult{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return SendResult{Err: err}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 == 2 {
		return SendResult{}
	}
	// 仅 token 真正失效时删除；INVALID_ARGUMENT 多半是请求体问题，不能误删 token。
	unreg := res.StatusCode == 404 ||
		strings.Contains(string(body), "UNREGISTERED") ||
		strings.Contains(string(body), "\"errorCode\": \"NOT_FOUND\"") ||
		strings.Contains(string(body), "\"errorCode\":\"NOT_FOUND\"")
	return SendResult{Unregistered: unreg, Err: fmt.Errorf("fcm %d: %s", res.StatusCode, truncate(body, 300))}
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}
