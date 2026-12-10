package console

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/im/internal/appauth"
)

func doJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestConsoleEndToEndRBACAndAppLifecycle(t *testing.T) {
	ctx := context.Background()
	store := appauth.NewMemoryStore()
	eng := appauth.NewEngine(store, appauth.ModeEnforce, nil)

	var kickedApps []string
	eng.SetKickAppHook(func(appID string) {
		kickedApps = append(kickedApps, appID)
	})

	api := New(Deps{
		Engine:    eng,
		JWTSecret: "test-console-secret",
	})
	initPw, err := api.Bootstrap(ctx, BootstrapOptions{
		SuperAdminEmail: "boss@goim.test",
		DefaultAppID:    "app_official",
	})
	if err != nil || initPw == "" {
		t.Fatalf("bootstrap failed: pw=%q err=%v", initPw, err)
	}

	// 1. 超管登录（首次登录须改密）
	rr := doJSON(t, api, http.MethodPost, Prefix+"auth/login", "", map[string]string{
		"email":    "boss@goim.test",
		"password": initPw,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("super admin login failed: %d %s", rr.Code, rr.Body.String())
	}
	var loginResp struct {
		Token string              `json:"token"`
		User  appauth.ConsoleUser `json:"user"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &loginResp)
	if !loginResp.User.MustChangePassword {
		t.Fatalf("expected must_change_password=true")
	}
	adminTok := loginResp.Token

	// 未改密前调用业务接口被 403 拦截
	if rr := doJSON(t, api, http.MethodGet, Prefix+"overview", adminTok, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 before password change, got %d", rr.Code)
	}

	// 修改密码
	if rr := doJSON(t, api, http.MethodPost, Prefix+"auth/change-password", adminTok, map[string]string{
		"old_password": initPw,
		"new_password": "newSuperPassword1!",
	}); rr.Code != http.StatusOK {
		t.Fatalf("change password failed: %d %s", rr.Code, rr.Body.String())
	}

	// 2. 超管创建两个普通开发者（配额为 1）
	rr = doJSON(t, api, http.MethodPost, Prefix+"developers", adminTok, map[string]any{
		"email":    "devA@app.test",
		"nickname": "Dev A",
		"max_apps": 1,
		"password": "devApassword",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create devA failed: %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(t, api, http.MethodPost, Prefix+"developers", adminTok, map[string]any{
		"email":    "devB@app.test",
		"nickname": "Dev B",
		"max_apps": 2,
		"password": "devBpassword",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create devB failed: %d %s", rr.Code, rr.Body.String())
	}

	// 开发者 A、B 登录
	rr = doJSON(t, api, http.MethodPost, Prefix+"auth/login", "", map[string]string{
		"email": "devA@app.test", "password": "devApassword",
	})
	var devALogin struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &devALogin)
	devATok := devALogin.Token

	rr = doJSON(t, api, http.MethodPost, Prefix+"auth/login", "", map[string]string{
		"email": "devB@app.test", "password": "devBpassword",
	})
	var devBLogin struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &devBLogin)
	devBTok := devBLogin.Token

	// 开发者无法访问超管接口
	if rr := doJSON(t, api, http.MethodGet, Prefix+"developers", devATok, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for dev on /developers, got %d", rr.Code)
	}

	// 3. Dev A 创建应用（配额=1，第 2 个应返回 403）
	rr = doJSON(t, api, http.MethodPost, Prefix+"apps", devATok, map[string]any{
		"name": "Paircast Prod",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("devA create app1 failed: %d %s", rr.Code, rr.Body.String())
	}
	var appResp struct {
		App appauth.App `json:"app"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &appResp)
	appID := appResp.App.AppID

	rr = doJSON(t, api, http.MethodPost, Prefix+"apps", devATok, map[string]any{"name": "Second App"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected quota 403 for devA 2nd app, got %d", rr.Code)
	}

	// 4. Dev B 越权访问 Dev A 的应用、包名、Key、用户全部应被 403 拦截
	for _, p := range []string{
		Prefix + "apps/" + appID,
		Prefix + "apps/" + appID + "/clients",
		Prefix + "apps/" + appID + "/keys",
		Prefix + "apps/" + appID + "/users",
	} {
		if rr := doJSON(t, api, http.MethodGet, p, devBTok, nil); rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for devB accessing %s, got %d", p, rr.Code)
		}
	}

	// 5. Dev A 添加包名并在线模拟校验
	rr = doJSON(t, api, http.MethodPost, Prefix+"apps/"+appID+"/clients", devATok, map[string]string{
		"platform":   "ios",
		"identifier": "app.paircast.ios",
		"remark":     "iOS Release",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add client failed: %d %s", rr.Code, rr.Body.String())
	}

	rr = doJSON(t, api, http.MethodPost, Prefix+"apps/"+appID+"/clients/simulate", devATok, map[string]string{
		"platform":   "ios",
		"identifier": "app.paircast.ios",
	})
	var simResp struct {
		Allowed bool   `json:"allowed"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &simResp)
	if !simResp.Allowed {
		t.Fatalf("expected allowed=true, got %+v", simResp)
	}

	// 6. Dev A 签发 API Key（明文 secret 一次性返回）并直接通过 Engine 验证
	rr = doJSON(t, api, http.MethodPost, Prefix+"apps/"+appID+"/keys", devATok, map[string]string{
		"name":   "Backend Key",
		"scopes": "users,messages",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create key failed: %d %s", rr.Code, rr.Body.String())
	}
	var keyResp struct {
		Key    appauth.APIKey `json:"key"`
		Secret string         `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &keyResp)
	if keyResp.Secret == "" || keyResp.Key.KeyID == "" {
		t.Fatalf("expected key_id and one-time secret, got %+v", keyResp)
	}
	body := []byte(`{"external_id":"u1"}`)
	mac := hmac.New(sha256.New, []byte(keyResp.Secret))
	mac.Write([]byte("POST\n/server/v1/users/token\n1700000000\nn1\n"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))
	if _, _, err := eng.VerifyServerHMAC(ctx, appID, keyResp.Key.KeyID, "POST", "/server/v1/users/token", "1700000000", "n1", body, sig, "users"); err != nil {
		t.Fatalf("newly created key should verify immediately: %v", err)
	}

	// 7. Dev A 导入应用内 IM 终端用户 & 吊销 Token & 禁用
	rr = doJSON(t, api, http.MethodPost, Prefix+"apps/"+appID+"/users", devATok, map[string]string{
		"external_id": "pc_001",
		"nickname":    "林小北",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("import im user failed: %d %s", rr.Code, rr.Body.String())
	}
	var imUserResp struct {
		User ImUserView `json:"user"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &imUserResp)
	if rr := doJSON(t, api, http.MethodPost, Prefix+"apps/"+appID+"/users/"+imUserResp.User.UID+"/revoke-token", devATok, nil); rr.Code != http.StatusOK {
		t.Fatalf("revoke token failed: %d", rr.Code)
	}

	// 8. 超管禁用 Dev A 的应用 → 触发 onKickApp 回调
	zero := 0
	rr = doJSON(t, api, http.MethodPatch, Prefix+"apps/"+appID, adminTok, map[string]any{
		"status": zero,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("super admin disable app failed: %d %s", rr.Code, rr.Body.String())
	}
	if len(kickedApps) != 1 || kickedApps[0] != appID {
		t.Fatalf("expected kick_app for %s, got %v", appID, kickedApps)
	}
}
