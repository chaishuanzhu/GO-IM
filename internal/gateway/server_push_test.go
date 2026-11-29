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
