// Package push 提供离线消息的 FCM / APNs 推送：token 存储、入队与投递。
package push

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Provider 推送通道。
const (
	ProviderFCM  = "fcm"
	ProviderAPNs = "apns"
)

// DeviceToken 是一台设备上的推送令牌。
type DeviceToken struct {
	UID       string `json:"uid"`
	DeviceID  string `json:"device_id"`
	Provider  string `json:"provider"` // fcm | apns
	Platform  string `json:"platform"` // ios | android
	Token     string `json:"token"`
	UpdatedAt int64  `json:"updated_at"` // Unix 毫秒
}

// TokenStore 按用户保存推送 token。
type TokenStore interface {
	Upsert(ctx context.Context, t DeviceToken) error
	Delete(ctx context.Context, uid, deviceID string) error
	DeleteToken(ctx context.Context, uid, token string) error
	List(ctx context.Context, uid string) ([]DeviceToken, error)
}

// MemoryTokenStore 进程内实现（无 Redis / MySQL 时）。
type MemoryTokenStore struct {
	mu    sync.RWMutex
	byUID map[string]map[string]DeviceToken // uid → device_id → token
}

// NewMemoryTokenStore 创建内存 token 库。
func NewMemoryTokenStore() *MemoryTokenStore {
	return &MemoryTokenStore{byUID: make(map[string]map[string]DeviceToken)}
}

// Upsert 实现 TokenStore。
func (s *MemoryTokenStore) Upsert(_ context.Context, t DeviceToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byUID[t.UID] == nil {
		s.byUID[t.UID] = make(map[string]DeviceToken)
	}
	s.byUID[t.UID][t.DeviceID] = t
	return nil
}

// Delete 实现 TokenStore。
func (s *MemoryTokenStore) Delete(_ context.Context, uid, deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.byUID[uid]; m != nil {
		delete(m, deviceID)
		if len(m) == 0 {
			delete(s.byUID, uid)
		}
	}
	return nil
}

// DeleteToken 按 token 字符串删除（厂商回报失效时）。
func (s *MemoryTokenStore) DeleteToken(_ context.Context, uid, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.byUID[uid]
	for id, t := range m {
		if t.Token == token {
			delete(m, id)
		}
	}
	if len(m) == 0 {
		delete(s.byUID, uid)
	}
	return nil
}

// List 实现 TokenStore。
func (s *MemoryTokenStore) List(_ context.Context, uid string) ([]DeviceToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.byUID[uid]
	out := make([]DeviceToken, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	return out, nil
}

// SanitizeDeviceID 与网关建连时的 device_id 规则一致。
func SanitizeDeviceID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 64 {
			break
		}
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeProvider 校验并规范化 provider / platform。
func NormalizeProvider(provider, platform string) (prov, plat string, ok bool) {
	prov = strings.ToLower(strings.TrimSpace(provider))
	plat = strings.ToLower(strings.TrimSpace(platform))
	switch prov {
	case ProviderFCM, ProviderAPNs:
	default:
		return "", "", false
	}
	switch plat {
	case "ios", "ipados", "android":
	default:
		// 允许空时按 provider 推断。
		if plat == "" {
			if prov == ProviderAPNs {
				plat = "ios"
			} else {
				plat = "android"
			}
		} else {
			return "", "", false
		}
	}
	if prov == ProviderAPNs && plat == "android" {
		return "", "", false
	}
	if prov == ProviderFCM && (plat == "ios" || plat == "ipados") {
		// iOS 也可走 FCM；允许。
	}
	return prov, plat, true
}

// TokenJSON 序列化存入 Redis field。
func TokenJSON(t DeviceToken) string {
	b, _ := json.Marshal(t)
	return string(b)
}

// ParseTokenJSON 反序列化。
func ParseTokenJSON(raw string) (DeviceToken, error) {
	var t DeviceToken
	err := json.Unmarshal([]byte(raw), &t)
	return t, err
}

// NowMs 当前 Unix 毫秒。
func NowMs() int64 { return time.Now().UnixMilli() }
