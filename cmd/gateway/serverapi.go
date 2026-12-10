package main

import (
	"log"
	"os"
	"strings"
	"time"

	"github.com/im/configs"
	"github.com/im/internal/appauth"
	"github.com/im/internal/gateway"
	"github.com/im/internal/repo"
	"github.com/im/internal/serverapi"
	"github.com/im/internal/webhook"
	"github.com/redis/go-redis/v9"
)

// setupServerAPI 创建服务端 API（/server/v1/*）。接入方凭证（应用 + API Key）来自控制台（appauth），
// 需要 MySQL（外部用户映射与令牌版本）。
func setupServerAPI(cfg *configs.Config, mysqlStore *repo.MySQLStore, rdb *redis.Client,
	groups gateway.GroupStore, server *gateway.Server, router *gateway.Router, mod serverapi.Moderation, appAuth *appauth.Engine) *serverapi.API {
	if cfg.Gateway.HasLegacyApps() {
		log.Printf("[main] WARNING: gateway.server_api 中的 apps 已不再读取；请在管理后台 /console/ 创建应用与 API Key，并删除 server_api 配置节点")
	}
	if mysqlStore == nil {
		log.Printf("[main] server api disabled: it needs MySQL")
		return nil
	}
	var nonces serverapi.NonceStore = &serverapi.MemoryNonceStore{}
	if rdb != nil {
		nonces = serverapi.RedisNonceStore{RDB: rdb}
	}
	// users/token 的最长有效期与登录令牌一致（jwt.expiration）。
	maxTTL := time.Duration(cfg.JWT.Expiration)
	deps := serverapi.Deps{
		AppAuth:     appAuth,
		Nonces:      nonces,
		Users:       mysqlStore,
		Groups:      groups,
		Accounts:    server,
		Messenger:   router,
		Moderation:  mod,
		MaxTokenTTL: maxTTL,
	}
	if avatars := server.Avatars(); avatars != nil {
		deps.Files = avatars
	}
	log.Printf("[main] server api enabled (credentials from console)")
	return serverapi.New(deps)
}

// setupWebhooks 创建接入方事件发布与投递。接入方来自控制台（webhook_url / webhook_secret / webhook_events），
// 每次读取最新配置，新建、修改或停用应用后无需重启。有 Redis 时事件存 Redis Stream（多网关共享），否则在进程内存中排队。
func setupWebhooks(cfg *configs.Config, rdb *redis.Client, eng *appauth.Engine) (*webhook.Publisher, *webhook.Dispatcher) {
	var queue webhook.Queue = webhook.NewMemoryQueue()
	if rdb != nil {
		consumer := cfg.Gateway.Grpc.NodeID
		if consumer == "" {
			consumer, _ = os.Hostname()
		}
		queue = webhook.NewRedisQueue(rdb, consumer)
		log.Printf("[main] webhooks: console-managed apps, Redis Stream queue (consumer=%s)", consumer)
	} else {
		log.Printf("[main] webhooks: console-managed apps, in-memory queue (lost on restart)")
	}
	targets := webhookTargets(eng)
	return webhook.NewPublisher(targets, queue), webhook.NewDispatcher(targets, queue)
}

// webhookTargets 返回启用中且配置了 webhook_url 的应用。未设置 webhook_secret 的应用无法签名，跳过。
func webhookTargets(eng *appauth.Engine) webhook.TargetSource {
	return func() []webhook.Target {
		apps := eng.ActiveApps()
		out := make([]webhook.Target, 0, len(apps))
		for _, a := range apps {
			if a.WebhookURL == "" || a.WebhookSecret == "" {
				continue
			}
			out = append(out, webhook.Target{AppID: a.AppID, URL: a.WebhookURL, Secret: a.WebhookSecret, Events: splitEvents(a.WebhookEvents)})
		}
		return out
	}
}

// splitEvents 把控制台里逗号分隔的事件列表拆开；空 = 订阅全部。
func splitEvents(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// setupBeforeSend 按发送方所属应用选择 before_send_url（控制台配置），未配置的应用直接放行。
func setupBeforeSend(eng *appauth.Engine) gateway.BeforeSendHook {
	return &webhook.AppHooks{
		Lookup: func(appID string) (webhook.HookConfig, bool) {
			a := eng.GetApp(appID)
			if a == nil || a.Status != 1 {
				return webhook.HookConfig{}, false
			}
			return webhook.HookConfig{URL: a.BeforeSendURL, Secret: a.WebhookSecret}, true
		},
	}
}
