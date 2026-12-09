package appauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis Pub/Sub 频道：用于多网关实时刷新缓存与广播禁用踢人。
const (
	ChannelReload  = "im:appauth:reload"
	ChannelKickApp = "im:appauth:kick_app"
)

// 客户端上报请求头。
const (
	HeaderAppID          = "X-App-Id"
	HeaderClientPlatform = "X-Client-Platform"
	HeaderClientPackage  = "X-Client-Package"
	HeaderAPIKey         = "X-Api-Key"
	HeaderKeyID          = "X-Key-Id"
)

type appRuntime struct {
	app     *App
	clients map[string]struct{} // key: platform + "\x00" + normalizedIdentifier
	keys    map[string]*APIKey  // key: key_id
}

type snapshot struct {
	apps map[string]*appRuntime
}

// Engine 提供零锁内存快照的多应用双通道校验引擎。
type Engine struct {
	store Store
	rdb   *redis.Client
	mode  atomic.Value // string: "off" | "warn" | "enforce"
	snap  atomic.Pointer[snapshot]

	onKickApp func(appID string)

	// 异步去重回写 API Key last_used_at，避免热路径写库。
	touchMu   sync.Mutex
	lastTouch map[string]int64
}

// NewEngine 创建校验引擎并立即加载首份快照。
func NewEngine(store Store, mode string, rdb *redis.Client) *Engine {
	e := &Engine{
		store:     store,
		rdb:       rdb,
		lastTouch: make(map[string]int64),
	}
	e.SetMode(mode)
	e.snap.Store(&snapshot{apps: make(map[string]*appRuntime)})
	_ = e.Reload(context.Background())
	return e
}

// SetMode 动态设置客户端校验模式（off / warn / enforce）。
func (e *Engine) SetMode(mode string) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeWarn:
		e.mode.Store(ModeWarn)
	case ModeEnforce:
		e.mode.Store(ModeEnforce)
	default:
		e.mode.Store(ModeOff)
	}
}

// Mode 返回当前校验模式。
func (e *Engine) Mode() string {
	v, _ := e.mode.Load().(string)
	if v == "" {
		return ModeOff
	}
	return v
}

// SetKickAppHook 注册应用被禁用时的本地踢人回调（由 Gateway 注入 Hub.KickByApp）。
func (e *Engine) SetKickAppHook(fn func(appID string)) {
	e.onKickApp = fn
}

// Store 返回底层持久化存储。
func (e *Engine) Store() Store { return e.store }

// Reload 从 Store 重建只读内存快照。
func (e *Engine) Reload(ctx context.Context) error {
	if e.store == nil {
		return nil
	}
	apps, err := e.store.ListApps(ctx, 0)
	if err != nil {
		return err
	}
	clients, err := e.store.ListClientIdentities(ctx, "")
	if err != nil {
		return err
	}
	keys, err := e.store.ListAPIKeys(ctx, "")
	if err != nil {
		return err
	}

	next := &snapshot{apps: make(map[string]*appRuntime, len(apps))}
	for _, a := range apps {
		next.apps[a.AppID] = &appRuntime{
			app:     a,
			clients: make(map[string]struct{}),
			keys:    make(map[string]*APIKey),
		}
	}
	for _, c := range clients {
		if !c.Enabled {
			continue
		}
		rt, ok := next.apps[c.AppID]
		if !ok {
			continue
		}
		rt.clients[clientKey(c.Platform, c.Identifier)] = struct{}{}
	}
	for _, k := range keys {
		if !k.Enabled {
			continue
		}
		rt, ok := next.apps[k.AppID]
		if !ok {
			continue
		}
		rt.keys[k.KeyID] = k
	}
	e.snap.Store(next)
	return nil
}

// NotifyReload 刷新本地缓存，并在配置了 Redis 时广播给集群内其他网关节点。
func (e *Engine) NotifyReload(ctx context.Context, appID string) {
	if err := e.Reload(ctx); err != nil {
		log.Printf("[appauth] reload failed: %v", err)
	}
	if e.rdb != nil {
		if err := e.rdb.Publish(ctx, ChannelReload, appID).Err(); err != nil {
			log.Printf("[appauth] publish reload: %v", err)
		}
	}
}

// NotifyKickApp 触发本节点踢人，并通过 Redis 广播其他网关踢出该应用的所有在线连接。
func (e *Engine) NotifyKickApp(ctx context.Context, appID string) {
	if e.onKickApp != nil {
		e.onKickApp(appID)
	}
	if e.rdb != nil {
		if err := e.rdb.Publish(ctx, ChannelKickApp, appID).Err(); err != nil {
			log.Printf("[appauth] publish kick_app: %v", err)
		}
	}
}

// StartSync 启动定时兜底刷新与 Redis Pub/Sub 订阅，直到 ctx 取消。
func (e *Engine) StartSync(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := e.Reload(ctx); err != nil {
					log.Printf("[appauth] periodic reload: %v", err)
				}
			}
		}
	}()

	if e.rdb == nil {
		return
	}
	go func() {
		sub := e.rdb.Subscribe(ctx, ChannelReload, ChannelKickApp)
		defer sub.Close()
		ch := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				switch msg.Channel {
				case ChannelReload:
					if err := e.Reload(ctx); err != nil {
						log.Printf("[appauth] pubsub reload: %v", err)
					}
				case ChannelKickApp:
					if e.onKickApp != nil && msg.Payload != "" {
						e.onKickApp(msg.Payload)
					}
				}
			}
		}
	}()
}

// GetApp 从内存快照读取应用信息（只读）。
func (e *Engine) GetApp(appID string) *App {
	s := e.snap.Load()
	if s == nil {
		return nil
	}
	rt := s.apps[appID]
	if rt == nil {
		return nil
	}
	return rt.app
}

// VerifyClientStrict 无视 mode，始终执行严格的客户端「AppID + 平台包名」校验。
// 用于管理后台的在线模拟校验工具，也作为 VerifyClient 的核心判定逻辑。
func (e *Engine) VerifyClientStrict(appID, platform, identifier string) (*App, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, ErrMissingAppID
	}
	s := e.snap.Load()
	if s == nil {
		return nil, ErrAppNotFound
	}
	rt := s.apps[appID]
	if rt == nil || rt.app == nil {
		return nil, ErrAppNotFound
	}
	if rt.app.Status != 1 {
		return nil, ErrAppDisabled
	}
	plat := strings.ToLower(strings.TrimSpace(platform))
	ident := normalizeIdentifier(plat, identifier)
	if plat == "" || ident == "" || len(rt.clients) == 0 {
		return nil, ErrPackageNotAllowed
	}
	if _, ok := rt.clients[clientKey(plat, ident)]; !ok {
		return nil, ErrPackageNotAllowed
	}
	return rt.app, nil
}

// VerifyClient 根据当前 mode（off / warn / enforce）校验客户端接入。
// 校验失败时（warn 或 enforce）异步记录一条 auth_reject 审计日志。
func (e *Engine) VerifyClient(ctx context.Context, appID, platform, identifier, source string) (*App, error) {
	mode := e.Mode()
	if mode == ModeOff {
		if appID != "" {
			return e.GetApp(appID), nil
		}
		return nil, nil
	}
	app, err := e.VerifyClientStrict(appID, platform, identifier)
	if err == nil {
		return app, nil
	}
	e.recordReject(ctx, source, appID, err.Error()+": "+platform+":"+identifier)
	if mode == ModeWarn {
		log.Printf("[appauth] WARN %s app=%q platform=%q pkg=%q: %v", source, appID, platform, identifier, err)
		return e.GetApp(appID), nil
	}
	return nil, err
}

// ExtractClientIdentity 从 HTTP 请求提取 app_id / platform / package（兼容 Header 与 Query）。
// Web 平台强制以浏览器发送的 Origin Header 为准，防止客户端伪造自定义头。
func ExtractClientIdentity(r *http.Request) (appID, platform, pkg string) {
	appID = strings.TrimSpace(r.Header.Get(HeaderAppID))
	if appID == "" {
		appID = strings.TrimSpace(r.URL.Query().Get("app_id"))
	}
	platform = strings.ToLower(strings.TrimSpace(r.Header.Get(HeaderClientPlatform)))
	if platform == "" {
		platform = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("platform")))
	}
	pkg = strings.TrimSpace(r.Header.Get(HeaderClientPackage))
	if pkg == "" {
		pkg = strings.TrimSpace(r.URL.Query().Get("pkg"))
	}
	if platform == "web" {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			pkg = origin
		}
	}
	return appID, platform, pkg
}

// VerifyServerAPIKey 校验服务端「AppID + API Key（<key_id>.<secret>）」与 Scope。
func (e *Engine) VerifyServerAPIKey(ctx context.Context, appID, rawAPIKey, requiredScope string) (*App, *APIKey, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, nil, ErrMissingAppID
	}
	s := e.snap.Load()
	if s == nil {
		return nil, nil, ErrAppNotFound
	}
	rt := s.apps[appID]
	if rt == nil || rt.app == nil {
		e.recordReject(ctx, "serverapi.apikey", appID, ErrAppNotFound.Error())
		return nil, nil, ErrAppNotFound
	}
	if rt.app.Status != 1 {
		e.recordReject(ctx, "serverapi.apikey", appID, ErrAppDisabled.Error())
		return nil, nil, ErrAppDisabled
	}
	dot := strings.IndexByte(rawAPIKey, '.')
	if dot <= 0 || dot >= len(rawAPIKey)-1 {
		e.recordReject(ctx, "serverapi.apikey", appID, "malformed api key")
		return nil, nil, ErrInvalidAPIKey
	}
	keyID := rawAPIKey[:dot]
	secret := rawAPIKey[dot+1:]
	k := rt.keys[keyID]
	if k == nil || !k.Enabled {
		e.recordReject(ctx, "serverapi.apikey", appID, "unknown key_id="+keyID)
		return nil, nil, ErrInvalidAPIKey
	}
	if k.AuthMode != AuthModeAPIKey && k.AuthMode != AuthModeBoth {
		e.recordReject(ctx, "serverapi.apikey", appID, "key_id="+keyID+" disallows apikey mode")
		return nil, nil, ErrInvalidAPIKey
	}
	if k.ExpiresAt > 0 && time.Now().Unix() > k.ExpiresAt {
		e.recordReject(ctx, "serverapi.apikey", appID, "expired key_id="+keyID)
		return nil, nil, ErrAPIKeyExpired
	}
	if !EqualHash(secret, k.SecretHash) {
		e.recordReject(ctx, "serverapi.apikey", appID, "bad secret for key_id="+keyID)
		return nil, nil, ErrInvalidAPIKey
	}
	if requiredScope != "" && !hasScope(k.Scopes, requiredScope) {
		e.recordReject(ctx, "serverapi.apikey", appID, "scope denied: "+requiredScope)
		return nil, nil, ErrScopeDenied
	}
	e.touchKeyUsed(k.KeyID)
	return rt.app, k, nil
}

// VerifyServerHMAC 使用 app_api_keys 中的 HMAC 密钥验签；keyID 为空时遍历该 App 下所有启用中的 HMAC Key。
func (e *Engine) VerifyServerHMAC(
	ctx context.Context,
	appID, keyID, method, path, timestamp, nonce string,
	body []byte,
	sig, requiredScope string,
) (*App, *APIKey, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, nil, ErrMissingAppID
	}
	s := e.snap.Load()
	if s == nil {
		return nil, nil, ErrAppNotFound
	}
	rt := s.apps[appID]
	if rt == nil || rt.app == nil {
		return nil, nil, ErrAppNotFound
	}
	if rt.app.Status != 1 {
		return nil, nil, ErrAppDisabled
	}

	now := time.Now().Unix()
	var candidates []*APIKey
	if keyID != "" {
		if k := rt.keys[keyID]; k != nil {
			candidates = append(candidates, k)
		}
	} else {
		for _, k := range rt.keys {
			candidates = append(candidates, k)
		}
	}

	for _, k := range candidates {
		if !k.Enabled || k.Secret == "" {
			continue
		}
		if k.AuthMode != AuthModeHMAC && k.AuthMode != AuthModeBoth {
			continue
		}
		if k.ExpiresAt > 0 && now > k.ExpiresAt {
			continue
		}
		expected := signHMAC(k.Secret, method, path, timestamp, nonce, body)
		if hmac.Equal([]byte(expected), []byte(sig)) {
			if requiredScope != "" && !hasScope(k.Scopes, requiredScope) {
				e.recordReject(ctx, "serverapi.hmac", appID, "scope denied: "+requiredScope)
				return nil, nil, ErrScopeDenied
			}
			e.touchKeyUsed(k.KeyID)
			return rt.app, k, nil
		}
	}
	return nil, nil, ErrInvalidAPIKey
}

func signHMAC(secret, method, path, timestamp, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	io.WriteString(mac, method+"\n"+path+"\n"+timestamp+"\n"+nonce+"\n")
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func hasScope(scopes, required string) bool {
	if scopes == "" || scopes == "*" {
		return true
	}
	for _, s := range strings.Split(scopes, ",") {
		if strings.TrimSpace(s) == required || strings.TrimSpace(s) == "*" {
			return true
		}
	}
	return false
}

func clientKey(platform, identifier string) string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	return plat + "\x00" + normalizeIdentifier(plat, identifier)
}

func normalizeIdentifier(platform, identifier string) string {
	ident := strings.TrimSpace(identifier)
	if platform == "web" {
		ident = strings.TrimRight(strings.ToLower(ident), "/")
	}
	return ident
}

func (e *Engine) touchKeyUsed(keyID string) {
	if e.store == nil {
		return
	}
	now := time.Now().Unix()
	e.touchMu.Lock()
	if prev, ok := e.lastTouch[keyID]; ok && now-prev < 60 {
		e.touchMu.Unlock()
		return
	}
	e.lastTouch[keyID] = now
	e.touchMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = e.store.TouchAPIKeyUsed(ctx, keyID, now)
	}()
}

func (e *Engine) recordReject(ctx context.Context, action, appID, detail string) {
	if e.store == nil {
		return
	}
	go func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = e.store.AppendAuditLog(c, &AuditLog{
			Category: "auth_reject",
			Actor:    "gateway",
			Action:   action,
			AppID:    appID,
			Target:   appID,
			Result:   "blocked",
			Detail:   detail,
		})
	}()
}
