package push

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/pkcs12"
)

// APNsConfig Apple Push Notification service（证书模式）。
type APNsConfig struct {
	Topic       string // bundle id
	P12         []byte // .p12 / .pfx
	P12Password string
	Production  bool
}

// APNsSender HTTP/2 APNs。
type APNsSender struct {
	cfg    APNsConfig
	client *http.Client
}

// NewAPNsSender 创建；缺凭证返回 error。
func NewAPNsSender(cfg APNsConfig) (*APNsSender, error) {
	if cfg.Topic == "" || len(cfg.P12) == 0 {
		return nil, fmt.Errorf("apns: incomplete config")
	}
	blocks, err := pkcs12.ToPEM(cfg.P12, cfg.P12Password)
	if err != nil {
		return nil, fmt.Errorf("apns parse p12: %w", err)
	}
	var certPEM, keyPEM bytes.Buffer
	for _, block := range blocks {
		if strings.Contains(block.Type, "PRIVATE KEY") {
			_ = pem.Encode(&keyPEM, block)
			continue
		}
		if block.Type == "CERTIFICATE" {
			_ = pem.Encode(&certPEM, block)
		}
	}
	if certPEM.Len() == 0 || keyPEM.Len() == 0 {
		return nil, fmt.Errorf("apns: p12 missing cert or key")
	}
	cert, err := tls.X509KeyPair(certPEM.Bytes(), keyPEM.Bytes())
	if err != nil {
		return nil, fmt.Errorf("apns load keypair: %w", err)
	}
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		},
	}
	return &APNsSender{
		cfg:    cfg,
		client: &http.Client{Timeout: 10 * time.Second, Transport: tr},
	}, nil
}

// LoadAPNsCertificate 从 GOIM_APNS_P12 或 GOIM_APNS_P12_FILE 读取。
func LoadAPNsCertificate() []byte {
	if v := strings.TrimSpace(os.Getenv("GOIM_APNS_P12")); v != "" {
		return []byte(v)
	}
	if path := strings.TrimSpace(os.Getenv("GOIM_APNS_P12_FILE")); path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			return b
		}
	}
	return nil
}

// LoadAPNsCertificatePassword 从 GOIM_APNS_P12_PASSWORD 读取。
func LoadAPNsCertificatePassword() string {
	return strings.TrimSpace(os.Getenv("GOIM_APNS_P12_PASSWORD"))
}

// Provider 实现 Sender。
func (s *APNsSender) Provider() string { return ProviderAPNs }

func (s *APNsSender) primaryHost() string {
	if s.cfg.Production {
		return "https://api.push.apple.com"
	}
	return "https://api.sandbox.push.apple.com"
}

func (s *APNsSender) fallbackHost() string {
	if s.cfg.Production {
		return "https://api.sandbox.push.apple.com"
	}
	return "https://api.push.apple.com"
}

// Send 实现 Sender。
// TestFlight / App Store 设备 token 只能打生产网关；Xcode 开发描述文件则是 sandbox。
// 配置的 apns_production 为优先端点；若返回 BadDeviceToken 则自动试另一端（universal 证书两端都通）。
func (s *APNsSender) Send(ctx context.Context, deviceToken string, n Notification) SendResult {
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
	res := s.post(ctx, s.primaryHost(), deviceToken, raw)
	if res.Err == nil {
		return res
	}
	if !strings.Contains(res.Err.Error(), "BadDeviceToken") {
		return res
	}
	alt := s.post(ctx, s.fallbackHost(), deviceToken, raw)
	if alt.Err == nil {
		return alt
	}
	// 两端都 BadDeviceToken / Unregistered 才清 token
	return alt
}

func (s *APNsSender) post(ctx context.Context, host, deviceToken string, raw []byte) SendResult {
	url := fmt.Sprintf("%s/3/device/%s", host, deviceToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return SendResult{Err: err}
	}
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
