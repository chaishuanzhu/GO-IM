package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/im/configs"
	"github.com/im/internal/pkg/jwt"
	"github.com/im/internal/pkg/snowflake"
	"github.com/im/internal/push"
)

func TestHandlePushTokenCRUD(t *testing.T) {
	hub := NewHub(100)
	sg, _ := snowflake.New(1)
	router := NewRouter(hub, hub, sg, nil, DefaultRouterConfig())
	mgr := jwt.New("test-secret", time.Hour)
	srv := NewServer(hub, router, mgr, nil, nil, nil, configs.AuthConfig{},
		time.Second, 3, configs.GatewayConnConfig{}, nil, sg, nil, 0, nil)
	store := push.NewMemoryTokenStore()
	srv.SetPushTokenStore(store)

	jwtTok := jwtToken(t, mgr, "alice", "alice")
	q := url.Values{"uid": {"alice"}, "token": {jwtTok}}

	body := `{"device_id":"phone1","provider":"fcm","platform":"android","token":"fcm-device-tok"}`
	req := httptest.NewRequest(http.MethodPost, "/device/push-token?"+q.Encode(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	list, _ := store.List(context.Background(), "alice")
	if len(list) != 1 || list[0].Token != "fcm-device-tok" || list[0].Provider != push.ProviderFCM {
		t.Fatalf("store: %+v", list)
	}

	req = httptest.NewRequest(http.MethodDelete, "/device/push-token?"+q.Encode()+"&device_id=phone1", nil)
	rec = httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	list, _ = store.List(context.Background(), "alice")
	if len(list) != 0 {
		t.Fatal("expected empty")
	}

	srv.SetPushTokenStore(nil)
	req = httptest.NewRequest(http.MethodPost, "/device/push-token?"+q.Encode(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503 got %d", rec.Code)
	}
}

// 自有客户端把 JWT 和推送令牌都放在表单里：JWT 字段名是 token，推送必须用 push_token。
func TestHandlePushTokenFormPushTokenNotJWT(t *testing.T) {
	hub := NewHub(100)
	sg, _ := snowflake.New(1)
	router := NewRouter(hub, hub, sg, nil, DefaultRouterConfig())
	mgr := jwt.New("test-secret", time.Hour)
	srv := NewServer(hub, router, mgr, nil, nil, nil, configs.AuthConfig{},
		time.Second, 3, configs.GatewayConnConfig{}, nil, sg, nil, 0, nil)
	store := push.NewMemoryTokenStore()
	srv.SetPushTokenStore(store)

	jwtTok := jwtToken(t, mgr, "alice", "alice")
	form := url.Values{
		"uid":        {"alice"},
		"token":      {jwtTok},
		"device_id":  {"phone1"},
		"provider":   {"fcm"},
		"platform":   {"android"},
		"push_token": {"real-fcm-registration-token"},
	}
	req := httptest.NewRequest(http.MethodPost, "/device/push-token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	list, _ := store.List(context.Background(), "alice")
	if len(list) != 1 || list[0].Token != "real-fcm-registration-token" {
		t.Fatalf("stored wrong token (JWT clash?): %+v", list)
	}

	// 旧客户端：JWT 与 FCM 都叫 token（JWT 在前）——取最后一个。
	legacy := url.Values{
		"uid":       {"bob"},
		"token":     {jwtToken(t, mgr, "bob", "bob")},
		"device_id": {"phone2"},
		"provider":  {"fcm"},
		"platform":  {"android"},
	}
	legacy.Add("token", "legacy-fcm-tok")
	req = httptest.NewRequest(http.MethodPost, "/device/push-token", strings.NewReader(legacy.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy dual token: %d %s", rec.Code, rec.Body.String())
	}
	list, _ = store.List(context.Background(), "bob")
	if len(list) != 1 || list[0].Token != "legacy-fcm-tok" {
		t.Fatalf("legacy dual token store: %+v", list)
	}

	// 仅 JWT、无 push_token → 400（避免再把 JWT 存成 FCM）。
	onlyJWT := url.Values{
		"uid":       {"alice"},
		"token":     {jwtTok},
		"device_id": {"phone3"},
		"provider":  {"fcm"},
		"platform":  {"android"},
	}
	req = httptest.NewRequest(http.MethodPost, "/device/push-token", strings.NewReader(onlyJWT.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.HandlePushToken(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400 without push_token, got %d %s", rec.Code, rec.Body.String())
	}
}
