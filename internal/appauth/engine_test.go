package appauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEngineClientVerification(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()

	// 创建两个应用：一个启用，一个禁用
	if err := store.CreateApp(ctx, &App{
		AppID:  "app_active",
		Name:   "Active App",
		Status: 1,
	}); err != nil {
		t.Fatalf("create active app: %v", err)
	}
	if err := store.CreateApp(ctx, &App{
		AppID:  "app_disabled",
		Name:   "Disabled App",
		Status: 0,
	}); err != nil {
		t.Fatalf("create disabled app: %v", err)
	}

	eng := NewEngine(store, ModeEnforce, nil)

	// 1. 没有任何包名白名单时，默认拒绝
	if _, err := eng.VerifyClient(ctx, "app_active", "ios", "com.demo.ios", "test"); err != ErrPackageNotAllowed {
		t.Fatalf("expected ErrPackageNotAllowed when whitelist is empty, got %v", err)
	}

	// 2. 添加白名单并刷新
	if err := store.AddClientIdentity(ctx, &ClientIdentity{
		AppID:      "app_active",
		Platform:   "ios",
		Identifier: "com.demo.ios",
		Enabled:    true,
	}); err != nil {
		t.Fatalf("add ios client: %v", err)
	}
	if err := store.AddClientIdentity(ctx, &ClientIdentity{
		AppID:      "app_active",
		Platform:   "web",
		Identifier: "https://Demo.App/",
		Enabled:    true,
	}); err != nil {
		t.Fatalf("add web client: %v", err)
	}
	eng.NotifyReload(ctx, "app_active")

	// 3. 合法包名放行
	app, err := eng.VerifyClient(ctx, "app_active", "ios", "com.demo.ios", "test")
	if err != nil || app == nil || app.AppID != "app_active" {
		t.Fatalf("expected allow for com.demo.ios, got app=%v err=%v", app, err)
	}

	// 4. Web Origin 大小写与末尾斜杠规范化放行
	if _, err := eng.VerifyClient(ctx, "app_active", "web", "https://demo.app", "test"); err != nil {
		t.Fatalf("expected web origin match, got %v", err)
	}

	// 5. 伪造包名拒绝
	if _, err := eng.VerifyClient(ctx, "app_active", "ios", "com.evil.clone", "test"); err != ErrPackageNotAllowed {
		t.Fatalf("expected ErrPackageNotAllowed for spoofed pkg, got %v", err)
	}

	// 6. 禁用应用拒绝
	if _, err := eng.VerifyClient(ctx, "app_disabled", "ios", "com.demo.ios", "test"); err != ErrAppDisabled {
		t.Fatalf("expected ErrAppDisabled, got %v", err)
	}

	// 7. 未知 AppID 拒绝
	if _, err := eng.VerifyClient(ctx, "app_ghost", "ios", "com.demo.ios", "test"); err != ErrAppNotFound {
		t.Fatalf("expected ErrAppNotFound, got %v", err)
	}

	// 8. warn 模式不阻断但记录告警
	eng.SetMode(ModeWarn)
	if _, err := eng.VerifyClient(ctx, "app_active", "ios", "com.evil.clone", "test"); err != nil {
		t.Fatalf("warn mode should not block, got %v", err)
	}

	// 9. Web 请求优先读取浏览器 Origin 头
	req := httptest.NewRequest(http.MethodPost, "/login?app_id=app_active", nil)
	req.Header.Set(HeaderClientPlatform, "web")
	req.Header.Set(HeaderClientPackage, "https://spoofed.example")
	req.Header.Set("Origin", "https://demo.app")
	appID, plat, pkg := ExtractClientIdentity(req)
	if appID != "app_active" || plat != "web" || pkg != "https://demo.app" {
		t.Fatalf("unexpected extracted identity: %q %q %q", appID, plat, pkg)
	}
}

func TestEngineServerAPIKeyAndHMAC(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()

	_ = store.CreateApp(ctx, &App{AppID: "app_srv", Name: "Server App", Status: 1})
	keyID, secret := GenerateAPIKeyPair()
	if err := store.CreateAPIKey(ctx, &APIKey{
		KeyID:      keyID,
		AppID:      "app_srv",
		Name:       "Prod Both",
		AuthMode:   AuthModeBoth,
		SecretHash: HashSecret(secret),
		Secret:     secret,
		Scopes:     "users,messages",
		Enabled:    true,
		ExpiresAt:  time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("create api key: %v", err)
	}

	eng := NewEngine(store, ModeEnforce, nil)

	// 1. API Key 校验通过
	raw := keyID + "." + secret
	if _, _, err := eng.VerifyServerAPIKey(ctx, "app_srv", raw, "users"); err != nil {
		t.Fatalf("expected apikey pass, got %v", err)
	}

	// 2. Scope 不足拒绝
	if _, _, err := eng.VerifyServerAPIKey(ctx, "app_srv", raw, "reports"); err != ErrScopeDenied {
		t.Fatalf("expected ErrScopeDenied, got %v", err)
	}

	// 3. 错误 Secret 拒绝
	if _, _, err := eng.VerifyServerAPIKey(ctx, "app_srv", keyID+".wrong", "users"); err != ErrInvalidAPIKey {
		t.Fatalf("expected ErrInvalidAPIKey, got %v", err)
	}

	// 4. HMAC-SHA256 验签通过
	body := []byte(`{"external_id":"u1"}`)
	ts := "1700000000"
	nonce := "n123"
	sig := signHMAC(secret, "POST", "/server/v1/users/token", ts, nonce, body)
	if _, _, err := eng.VerifyServerHMAC(ctx, "app_srv", keyID, "POST", "/server/v1/users/token", ts, nonce, body, sig, "users"); err != nil {
		t.Fatalf("expected hmac pass, got %v", err)
	}

	// 5. 篡改 body 验签失败
	if _, _, err := eng.VerifyServerHMAC(ctx, "app_srv", keyID, "POST", "/server/v1/users/token", ts, nonce, []byte(`{}`), sig, "users"); err != ErrInvalidAPIKey {
		t.Fatalf("expected hmac reject on tampered body, got %v", err)
	}
}

func TestSecretBoxRoundTrip(t *testing.T) {
	box := NewSecretBox("my-super-secret-master-key")
	ct, err := box.Encrypt("gsec_hello_world_123456")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	pt, err := box.Decrypt(ct)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if pt != "gsec_hello_world_123456" {
		t.Fatalf("roundtrip mismatch: got %q", pt)
	}
}
