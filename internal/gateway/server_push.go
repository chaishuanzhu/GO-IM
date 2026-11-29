package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/im/internal/push"
)

// SetPushTokenStore 注入推送 token 存储；nil 时 /device/push-token 返回 503。
func (s *Server) SetPushTokenStore(store push.TokenStore) {
	s.pushTokens = store
}

// HandlePushToken POST 注册 / DELETE 注销设备推送令牌（JWT）。
// 接受 application/x-www-form-urlencoded 或 application/json。
func (s *Server) HandlePushToken(w http.ResponseWriter, r *http.Request) {
	if s.pushTokens == nil {
		http.Error(w, "push not configured", http.StatusServiceUnavailable)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}
	switch r.Method {
	case http.MethodPost:
		s.registerPushToken(w, r, claims.UID)
	case http.MethodDelete:
		s.deletePushToken(w, r, claims.UID)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

type pushTokenBody struct {
	DeviceID string `json:"device_id"`
	Provider string `json:"provider"`
	Platform string `json:"platform"`
	// PushToken 是设备推送令牌。表单里 JWT 也叫 token，必须用 push_token 区分。
	PushToken string `json:"push_token"`
	Token     string `json:"token"` // JSON 兼容旧字段；表单勿用（会撞上 JWT）
}

func (s *Server) readPushTokenBody(r *http.Request) pushTokenBody {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		var b pushTokenBody
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		_ = json.Unmarshal(raw, &b)
		b.Token = firstNonEmpty(b.PushToken, b.Token)
		return b
	}
	_ = r.ParseForm()
	return pushTokenBody{
		DeviceID: firstNonEmpty(r.FormValue("device_id"), r.URL.Query().Get("device_id")),
		Provider: firstNonEmpty(r.FormValue("provider"), r.URL.Query().Get("provider")),
		Platform: firstNonEmpty(r.FormValue("platform"), r.URL.Query().Get("platform")),
		Token:    formDevicePushToken(r),
	}
}

// formDevicePushToken 读设备推送令牌。
// 优先 push_token；旧客户端把 JWT 与 FCM 都叫 token（JWT 在前），取最后一个 token。
func formDevicePushToken(r *http.Request) string {
	if v := firstNonEmpty(r.FormValue("push_token"), r.URL.Query().Get("push_token")); v != "" {
		return v
	}
	vals := r.PostForm["token"]
	if len(vals) >= 2 {
		return strings.TrimSpace(vals[len(vals)-1])
	}
	return ""
}

func (s *Server) registerPushToken(w http.ResponseWriter, r *http.Request, uid string) {
	body := s.readPushTokenBody(r)
	deviceID := push.SanitizeDeviceID(body.DeviceID)
	token := strings.TrimSpace(body.Token)
	if deviceID == "" || token == "" {
		http.Error(w, "device_id and token required", http.StatusBadRequest)
		return
	}
	prov, plat, ok := push.NormalizeProvider(body.Provider, body.Platform)
	if !ok {
		http.Error(w, "invalid provider or platform", http.StatusBadRequest)
		return
	}
	t := push.DeviceToken{
		UID:       uid,
		DeviceID:  deviceID,
		Provider:  prov,
		Platform:  plat,
		Token:     token,
		UpdatedAt: push.NowMs(),
	}
	if err := s.pushTokens.Upsert(r.Context(), t); err != nil {
		http.Error(w, "store failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Server) deletePushToken(w http.ResponseWriter, r *http.Request, uid string) {
	body := s.readPushTokenBody(r)
	deviceID := push.SanitizeDeviceID(body.DeviceID)
	if deviceID == "" {
		deviceID = push.SanitizeDeviceID(firstNonEmpty(r.URL.Query().Get("device_id")))
	}
	if deviceID == "" {
		http.Error(w, "device_id required", http.StatusBadRequest)
		return
	}
	if err := s.pushTokens.Delete(r.Context(), uid, deviceID); err != nil {
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
