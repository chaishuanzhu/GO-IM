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

func (s *APNsSender) host() string {
	if s.cfg.Production {
		return "https://api.push.apple.com"
	}
	return "https://api.sandbox.push.apple.com"
}

// Send 实现 Sender。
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
	url := fmt.Sprintf("%s/3/device/%s", s.host(), deviceToken)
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
