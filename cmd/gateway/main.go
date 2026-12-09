package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	_ "net/http/pprof" // 在 DefaultServeMux 上注册 pprof 处理器
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/im/api/openapi"
	"github.com/im/configs"
	"github.com/im/internal/appauth"
	"github.com/im/internal/console"
	"github.com/im/internal/gateway"
	"github.com/im/internal/moderation"
	"github.com/im/internal/mq"
	"github.com/im/internal/observability"
	"github.com/im/internal/pkg/jwt"
	"github.com/im/internal/pkg/snowflake"
	"github.com/im/internal/push"
	"github.com/im/internal/repo"
	"github.com/im/internal/serverapi"
	"github.com/im/internal/webhook"
	consoleui "github.com/im/web/console"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// App 持有已初始化的应用组件。
type App struct {
	Hub           gateway.ClientRegistry
	Server        *gateway.Server
	Config        *configs.Config
	redisClient   *redis.Client           // Redis 禁用或不可用时为 nil
	snowLease     *snowflake.Lease        // Redis 不可用（使用固定 worker ID）时为 nil
	mysqlStore    *repo.MySQLStore        // MySQL 禁用时为 nil
	kafkaProducer *mq.Producer            // Kafka 禁用时为 nil
	logicClient   *gateway.LogicClient    // Logic gRPC 禁用时为 nil
	grpcServer    *grpc.Server            // gRPC 禁用（单节点模式）时为 nil
	grpcForwarder *gateway.GrpcForwarder  // 多网关禁用时为 nil
	clusterMgr    *gateway.ClusterManager // 多网关禁用时为 nil
	pprofServer   *http.Server            // pprof 禁用时为 nil
	router        *gateway.Router         // 用于清理（去重缓存、限流器）
	metrics       *observability.Metrics  // Prometheus 指标记录器
	serverAPI     *serverapi.API          // 未配置 server_api.apps 时为 nil
	serverApps    *serverapi.Registry
	appAuth       *appauth.Engine            // 多应用双通道准入校验引擎
	consoleAPI    *console.API               // 多应用管理后台 API（/console/v1/*）
	webhooks      *webhook.Publisher         // 没有接入方配置 webhook_url 时为 nil
	webhookDisp   *webhook.Dispatcher
	grpcHandler   *gateway.GrpcGatewayServer // 多网关禁用时为 nil；用于挂接推送 Offline hook
	pushCancel    context.CancelFunc         // 推送 Dispatcher 取消
}

// NewApp 根据配置初始化所有应用组件。
func NewApp(cfg *configs.Config) (*App, error) {
	jwtMgr := jwt.New(cfg.JWT.Secret, time.Duration(cfg.JWT.Expiration))
	hub := gateway.NewHub(cfg.Gateway.Conn.OfflineMaxSize)

	// 组装离线存储：先尝试 Redis，失败则回退到内存 Hub。
	var offlineStore gateway.OfflineStore = hub
	var rdb *redis.Client
	if cfg.Gateway.Redis.Addr != "" {
		rdb = redis.NewClient(&redis.Options{
			Addr:     cfg.Gateway.Redis.Addr,
			Password: cfg.Gateway.Redis.Password,
			DB:       cfg.Gateway.Redis.DB,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := rdb.Ping(ctx).Err(); err != nil {
			log.Printf("[main] Redis ping failed (%v), falling back to in-memory offline store", err)
			rdb.Close()
			rdb = nil
		} else {
			log.Printf("[main] Redis connected at %s, using Redis offline store", cfg.Gateway.Redis.Addr)
			rs := gateway.NewRedisStore(rdb, cfg.Gateway.Conn.OfflineMaxSize)
			rs.WithFallback(hub)
			offlineStore = rs
		}
	} else {
		log.Printf("[main] Redis disabled (empty addr), using in-memory offline store")
	}

	snow, snowLease, err := newSnowflake(rdb, cfg.Snow.WorkerID)
	if err != nil {
		return nil, err
	}

	// 如果启用则初始化 MySQL 存储。
	var mysqlStore *repo.MySQLStore
	if cfg.Gateway.MySQL.Enabled {
		var err error
		mysqlStore, err = repo.ConnectMySQLWithRetry(cfg.Gateway.MySQL.DSN, repo.MySQLPoolConfig{
			MaxOpenConns:    cfg.Gateway.MySQL.MaxOpenConns,
			MaxIdleConns:    cfg.Gateway.MySQL.MaxIdleConns,
			ConnMaxLifetime: time.Duration(cfg.Gateway.MySQL.ConnMaxLifetime),
			ConnMaxIdleTime: time.Duration(cfg.Gateway.MySQL.ConnMaxIdleTime),
		}, time.Duration(cfg.Gateway.MySQL.StartupTimeout))
		if err != nil {
			if !cfg.Gateway.MySQL.Optional {
				return nil, fmt.Errorf("mysql enabled but unavailable: %w", err)
			}
			log.Printf("[main] MySQL init failed (%v), continuing without persistence", err)
			initErr := fmt.Errorf("init failed, running without persistence: %w", err)
			gateway.RegisterHealthCheck("mysql", func(context.Context) error { return initErr })
		} else {
			log.Printf("[main] MySQL connected at %s", repo.RedactDSN(cfg.Gateway.MySQL.DSN))
		}
		// 从配置中引导初始化管理员用户（幂等 —— 每次启动都会执行）。
		if mysqlStore != nil && len(cfg.AdminUIDs) > 0 {
			for _, adminUID := range cfg.AdminUIDs {
				if err := mysqlStore.UpdateUserRole(context.Background(), adminUID, "admin"); err != nil {
					log.Printf("[main] WARNING: could not promote admin %s: %v", adminUID, err)
				} else {
					log.Printf("[main] admin user %s ensured", adminUID)
				}
			}
		}
	}

	var msgStore repo.MessageStore
	var userStore repo.UserStore
	if mysqlStore != nil {
		msgStore = mysqlStore
		userStore = mysqlStore
	}

	// 如果启用则初始化 Kafka 生产者。
	var kafkaProducer *mq.Producer
	if cfg.Gateway.Kafka.Enabled && len(cfg.Gateway.Kafka.Brokers) > 0 {
		kafkaCfg := mq.ProducerConfig{
			Brokers: cfg.Gateway.Kafka.Brokers,
			Topic:   cfg.Gateway.Kafka.Topic,
		}
		if kafkaCfg.Topic == "" {
			kafkaCfg.Topic = "im.message.persist"
		}
		var err error
		kafkaProducer, err = mq.NewProducer(kafkaCfg)
		if err != nil {
			log.Printf("[main] Kafka producer init failed (%v), falling back to direct MySQL", err)
			kafkaProducer = nil
		}
	}

	// 如果配置了则初始化 Logic gRPC 客户端。
	logicClient, err := gateway.NewLogicClient(cfg.Gateway.LogicGateway.Addr)
	if err != nil {
		log.Printf("[main] Logic gRPC client init failed (%v), will use local MessageStore", err)
	}

	// 根据网关配置构建路由配置。
	routerCfg := gateway.RouterConfig{
		DedupTTL:              time.Duration(cfg.Gateway.DedupTTL),
		PersistConcurrency:    cfg.Gateway.PersistConcurrency,
		PersistQueueSize:      cfg.Gateway.PersistQueueSize,
		PersistBatchSize:      cfg.Gateway.PersistBatchSize,
		PersistFlushInterval:  time.Duration(cfg.Gateway.PersistFlushInterval),
		PersistBatchWorkers:   cfg.Gateway.PersistBatchWorkers,
		PersistEnqueueTimeout: time.Duration(cfg.Gateway.PersistEnqueueTimeout),
		PersistMaxRetries:     cfg.Gateway.PersistMaxRetries,
		PersistShutdownWait:   time.Duration(cfg.Stability.ShutdownTimeout),
		RecallWindowMs:        cfg.Gateway.RecallWindowMs,
		HistoryDefaultLimit:   cfg.Gateway.HistoryDefaultLimit,
		SearchDefaultLimit:    cfg.Gateway.SearchDefaultLimit,
		RateLimitCleanup:      time.Duration(cfg.Gateway.RateLimit.CleanupInterval),
	}
	router := gateway.NewRouter(hub, offlineStore, snow, msgStore, routerCfg)
	if kafkaProducer != nil {
		router.SetKafkaProducer(kafkaProducer)
	}
	if logicClient != nil {
		router.SetLogicClient(logicClient)
	}

	// 根据配置组装限流。
	if cfg.Gateway.RateLimit.Enabled {
		router.SetRateLimit(cfg.Gateway.RateLimit.Rate, cfg.Gateway.RateLimit.Burst)
	}

	// 多端登录策略与是否开放注册：配置文件给默认值，管理后台改过的以数据库为准（见 SettingsManager）。
	var settingsStore repo.SettingsStore
	if mysqlStore != nil {
		settingsStore = mysqlStore
	}
	settings := gateway.NewSettingsManager(gateway.SystemSettings{
		MultiDevice:      gateway.ParseDevicePolicy(cfg.Gateway.Auth.MultiDevice),
		RegistrationOpen: !cfg.Gateway.Auth.DisableRegistration,
	}, settingsStore, func(s gateway.SystemSettings) { hub.SetDevicePolicy(s.MultiDevice) })
	log.Printf("[main] default settings: multi_device=%s registration_open=%t", settings.Get().MultiDevice, settings.Get().RegistrationOpen)
	if cfg.Stability.MaxConnections > 0 {
		hub.SetMaxConnections(cfg.Stability.MaxConnections)
	}

	// 构建 Prometheus 指标记录器并注入 Router。
	// 实时状态回调在 /metrics 被抓取时惰性求值(线程安全)。
	metrics := observability.NewMetrics(observability.Options{
		OnlineConnections: func() int { return hub.Count(context.Background()) },
		RateLimitStats:    func() (int64, int64) { return router.RateLimitStats() },
		DedupMarks:        func() int64 { return router.DedupMarks() },
		GnetPoolDrops:     func() int64 { return gateway.GnetPoolDrops() },
		PersistQueueStats: func() (int, int) { return router.PersistQueueStats() },
	})
	router.SetMetrics(metrics)

	// --- 多网关水平扩展 ---
	var grpcForwarder *gateway.GrpcForwarder
	var grpcSrv *grpc.Server
	var clusterMgr *gateway.ClusterManager
	var grpcGW *gateway.GrpcGatewayServer

	if cfg.Gateway.Grpc.Addr != "" && cfg.Gateway.Grpc.NodeID != "" {
		// 构建包含所有对端节点与自身的哈希环。
		hr := gateway.NewHashRing(150) // 每个物理节点 150 个虚拟节点
		for nodeID := range cfg.Gateway.Grpc.PeerAddrs {
			hr.Add(nodeID)
		}
		hr.Add(cfg.Gateway.Grpc.NodeID) // 包含自身

		// 创建用于跨节点消息投递的 gRPC 转发器。
		grpcForwarder = gateway.NewGrpcForwarder(
			hr,
			cfg.Gateway.Grpc.NodeID,
			cfg.Gateway.Grpc.PeerAddrs,
			time.Duration(cfg.Gateway.Grpc.ForwardDialTimeout),
			time.Duration(cfg.Gateway.Grpc.ForwardRPCTimeout),
		)

		// 注入到路由中。
		router.SetHashRing(hr)
		router.SetForwarder(grpcForwarder)
		router.SetThisNodeID(cfg.Gateway.Grpc.NodeID)

		// 创建处理传入转发消息的 gRPC 服务器处理器。
		grpcGW = gateway.NewGrpcGatewayServer(hub, offlineStore, cfg.Gateway.Grpc.NodeID)
		grpcGW.SetOnlineOnly(router.OnlineOnly)
		grpcSrv, err = gateway.StartGrpcServer(cfg.Gateway.Grpc.Addr, grpcGW)
		if err != nil {
			log.Printf("[main] gRPC server start failed (%v), continuing without multi-gateway", err)
			grpcSrv = nil
			grpcGW = nil
		}

		// 设置动态集群（健康检查 + 可选的 Redis 服务发现）。
		if grpcSrv != nil {
			clusterCfg := gateway.ClusterConfig{
				ThisNodeID: cfg.Gateway.Grpc.NodeID,
				ThisAddr:   cfg.Gateway.Grpc.Addr,
			}
			if cfg.Gateway.Grpc.Discovery.HealthInterval > 0 {
				clusterCfg.HealthInterval = time.Duration(cfg.Gateway.Grpc.Discovery.HealthInterval)
			}

			// 当配置了 Redis 服务发现且 Redis 可用时启用。
			if cfg.Gateway.Grpc.Discovery.Mode == "redis" && rdb != nil {
				clusterCfg.Redis = rdb
				if cfg.Gateway.Grpc.Discovery.RedisKey != "" {
					clusterCfg.RedisPrefix = cfg.Gateway.Grpc.Discovery.RedisKey
				}
				if cfg.Gateway.Grpc.Discovery.TTL > 0 {
					clusterCfg.TTL = time.Duration(cfg.Gateway.Grpc.Discovery.TTL)
				}
				log.Printf("[main] cluster discovery mode: redis (key=%s ttl=%s)",
					clusterCfg.RedisPrefix, clusterCfg.TTL)
			} else {
				log.Printf("[main] cluster discovery mode: static (peer_addrs)")
			}

			clusterMgr = gateway.NewClusterManager(hr, grpcForwarder, clusterCfg)
			clusterMgr.Start(context.Background())
		}

		log.Printf("[main] multi-gateway mode enabled: node=%s gRPC=%s peers=%d",
			cfg.Gateway.Grpc.NodeID, cfg.Gateway.Grpc.Addr, len(cfg.Gateway.Grpc.PeerAddrs))
	}

	// --- 群聊支持 ---
	var groupStore gateway.GroupStore
	if mysqlStore != nil {
		groupStore = gateway.NewMySQLGroupStore(mysqlStore.DB(), snow)
		log.Printf("[main] using MySQL group store")
	} else {
		groupStore = gateway.NewInMemoryGroupStore(snow)
		log.Printf("[main] using in-memory group store")
	}
	// --- 接入方 webhook 与发送前回调 ---
	webhooks, webhookDispatcher := setupWebhooks(cfg, rdb)
	if webhooks != nil {
		groupStore = webhook.WrapGroupStore(groupStore, webhooks)
		router.SetMessageEvents(webhook.MessageEvents{P: webhooks})
	}
	if hook := setupBeforeSend(cfg); hook != nil {
		router.SetBeforeSend(hook)
	}
	router.SetGroupStore(groupStore)

	// --- 去重 Redis 持久化 ---
	if rdb != nil {
		router.SetDedupRedis(rdb)
		log.Printf("[main] dedup: Redis durability enabled")
	}

	// --- 好友关系管理 ---
	if mysqlStore != nil {
		router.SetFriendStore(mysqlStore)
		log.Printf("[main] friend system enabled (MySQL)")
	} else {
		log.Printf("[main] friend system disabled (no MySQL)")
	}

	// --- 已读/未读回执跟踪 ---
	// 有 Redis 时放 Redis:多网关、多设备共享同一份计数。
	if rdb != nil {
		router.SetUnreadTracker(gateway.NewRedisUnreadTracker(rdb))
		log.Printf("[main] unread tracker: redis")
	} else {
		router.SetUnreadTracker(gateway.NewInMemoryUnreadTracker())
	}

	// --- 文件/图片消息的对象存储 ---
	var objectStore gateway.ObjectStore
	if cfg.Gateway.ObjectStorage.Enabled {
		minioStore, err := gateway.NewMinioStore(context.Background(), cfg.Gateway.ObjectStorage)
		if err != nil {
			log.Printf("[main] MinIO init failed (%v), falling back to in-memory object store", err)
			objectStore = gateway.NewInMemoryObjectStore()
		} else {
			objectStore = minioStore
		}
	} else {
		log.Printf("[main] Object storage disabled (enabled=false), using in-memory object store")
		objectStore = gateway.NewInMemoryObjectStore()
	}

	server := gateway.NewServer(
		hub, router, jwtMgr,
		userStore, msgStore, groupStore, cfg.Gateway.Auth,
		time.Duration(cfg.Gateway.Heartbeat),
		cfg.Gateway.HeartbeatFail,
		cfg.Gateway.Conn,
		cfg.Gateway.CheckOrigin,
		snow, objectStore, cfg.Gateway.ObjectStorage.LegacyMaxUpload,
		cfg.AdminUIDs,
	)
	server.SetSettings(settings)

	var db *sql.DB
	if mysqlStore != nil {
		db = mysqlStore.DB()
	}

	// --- 屏蔽与举报 ---
	var modStore moderation.Store = moderation.NewMemoryStore()
	if db != nil {
		mysqlMod, err := moderation.NewMySQLStore(db)
		if err != nil {
			return nil, fmt.Errorf("moderation: %w", err)
		}
		modStore = mysqlMod
	} else {
		log.Printf("[main] moderation: in-memory store (no MySQL), blocks and reports are lost on restart")
	}
	modSvc := moderation.NewService(modStore)
	if webhooks != nil {
		modSvc.OnReport(webhook.ReportHook(webhooks))
	}
	server.SetModeration(modSvc)
	router.SetBlockChecker(modSvc)
	if grpcForwarder != nil {
		server.SetPeerBroadcaster(grpcForwarder)
	}

	// --- 文件记录(按会话鉴权)与客户端直传 ---
	var fileStore repo.FileStore = gateway.NewInMemoryFileStore()
	if mysqlStore != nil {
		fileStore = mysqlStore
	}
	server.SetFileStore(fileStore)
	router.SetFileStore(fileStore)
	if ms, ok := objectStore.(*gateway.MinioStore); ok && ms.DirectEnabled() {
		osCfg := cfg.Gateway.ObjectStorage
		server.SetDirectUpload(ms, osCfg.MaxUpload,
			time.Duration(osCfg.PresignUploadTTL), time.Duration(osCfg.PresignDownloadTTL))
		log.Printf("[main] direct upload enabled via %s (max %d bytes)", osCfg.PublicEndpoint, osCfg.MaxUpload)
	} else {
		log.Printf("[main] direct upload disabled (object_storage.public_endpoint not set), clients use POST /upload")
	}

	// --- 接入方服务端 API(/server/v1/*) ---
	// --- 多应用双通道准入校验与管理后台（/console/v1/*） ---
	var appAuthStore appauth.Store
	if mysqlStore != nil {
		var sErr error
		appAuthStore, sErr = appauth.NewMySQLStore(mysqlStore.DB(), appauth.NewSecretBox(cfg.Gateway.Console.MasterKey))
		if sErr != nil {
			return nil, fmt.Errorf("init appauth mysql store: %w", sErr)
		}
	} else {
		appAuthStore = appauth.NewMemoryStore()
	}
	appAuthEng := appauth.NewEngine(appAuthStore, cfg.Gateway.AppAuth.Mode, rdb)
	appAuthEng.SetKickAppHook(func(appID string) {
		n := hub.KickByApp(appID, "app disabled")
		if n > 0 {
			log.Printf("[appauth] kicked %d local connection(s) for disabled app %s", n, appID)
		}
	})
	server.SetAppAuth(appAuthEng)

	var consoleAPI *console.API
	if cfg.Gateway.Console.Enabled {
		cSecret := cfg.Gateway.Console.JWTSecret
		if cSecret == "" {
			cSecret = cfg.JWT.Secret + ":console"
		}
		var imUserSvc console.ImUserService
		if mysqlStore != nil {
			imUserSvc = &console.GatewayUserAdapter{
				Users: mysqlStore,
				IsOnline: func(ctx context.Context, uid string) bool {
					return hub.IsOnline(ctx, uid)
				},
				OnlineCount: func(ctx context.Context) int {
					return hub.Count(ctx)
				},
				SetDisabled:  server.SetAccountDisabled,
				RevokeTokens: server.RevokeTokens,
			}
		}
		consoleAPI = console.New(console.Deps{
			Engine:    appAuthEng,
			JWTSecret: cSecret,
			ImUsers:   imUserSvc,
		})
	}

	serverAPI, serverApps, err := setupServerAPI(cfg, mysqlStore, rdb, groupStore, server, router, modSvc, appAuthEng)
	if err != nil {
		return nil, fmt.Errorf("server api: %w", err)
	}

	var webhookPresence func(string)
	if webhooks != nil {
		webhookPresence = webhook.PresenceHook(webhooks, hub)
		hub.SetPresenceHook(webhookPresence)
	}

	// 在线状态:有 Redis 时每个网关维护一张位图(im:online:{node}),查询时合并所有网关。
	if rdb != nil {
		node := cfg.Gateway.Grpc.NodeID
		if node == "" {
			node, _ = os.Hostname()
		}
		if node == "" {
			node = "gateway"
		}
		rp := gateway.NewRedisPresence(rdb, hub, node)
		hub.SetPresenceHook(func(uid string) {
			rp.Changed(context.Background(), uid)
			if webhooks != nil {
				webhookPresence(uid)
			}
		})
		server.SetPresence(rp)
		log.Printf("[main] presence: redis bitmap (node=%s)", node)
	}

	// --- 离线推送 FCM / APNs（自有客户端；push.enabled 默认 false）---
	var pushCancel context.CancelFunc
	if cfg.Gateway.Push.Enabled {
		tokenStore := setupPushTokenStore(rdb, mysqlStore)
		server.SetPushTokenStore(tokenStore)
		var queue push.Queue
		if rdb != nil {
			consumer := cfg.Gateway.Grpc.NodeID
			if consumer == "" {
				consumer, _ = os.Hostname()
			}
			queue = push.NewRedisQueue(rdb, consumer)
		} else {
			queue = push.NewMemoryQueue(2048)
			log.Printf("[main] push: Redis unavailable, using in-memory queue (single-node only)")
		}
		fg := hubForeground{hub: hub}
		nicks := push.UserNicknames{Get: func(ctx context.Context, uid string) (string, error) {
			if userStore == nil {
				return uid, nil
			}
			u, err := userStore.GetByUID(ctx, uid)
			if err != nil || u == nil {
				return uid, err
			}
			if u.Nickname != "" {
				return u.Nickname, nil
			}
			return uid, nil
		}}
		pub := push.NewPublisher(queue, fg, nicks, cfg.Gateway.Push.IncludeBody)
		router.SetPushNotify(pub.NotifyOffline)
		hooked := &push.HookedOffline{Inner: offlineStore, Publisher: pub}
		router.SetOfflineStore(hooked)
		if grpcGW != nil {
			grpcGW.SetOfflineStore(hooked)
			grpcGW.SetPushNotify(router.TryPush)
		}
		senders := map[string]push.Sender{}
		if creds := push.LoadFCMCredentials(); len(creds) > 0 {
			if s, err := push.NewFCMSender(push.FCMConfig{
				ProjectID: cfg.Gateway.Push.FCMProjectID, CredentialsJSON: creds,
			}); err != nil {
				log.Printf("[main] push: FCM init failed: %v", err)
			} else {
				senders[push.ProviderFCM] = s
				log.Printf("[main] push: FCM enabled")
			}
		} else {
			log.Printf("[main] push: FCM credentials missing (GOIM_FCM_CREDENTIALS / _FILE)")
		}
		if cert := push.LoadAPNsCertificate(); len(cert) > 0 {
			if s, err := push.NewAPNsSender(push.APNsConfig{
				Topic: cfg.Gateway.Push.APNsTopic,
				P12:   cert, P12Password: push.LoadAPNsCertificatePassword(),
				Production: cfg.Gateway.Push.APNsProduction,
			}); err != nil {
				log.Printf("[main] push: APNs init failed: %v", err)
			} else {
				senders[push.ProviderAPNs] = s
				log.Printf("[main] push: APNs enabled (production=%v)", cfg.Gateway.Push.APNsProduction)
			}
		} else {
			log.Printf("[main] push: APNs certificate missing (GOIM_APNS_P12 / _FILE)")
		}
		debounce := push.NewDebouncer(rdb, cfg.Gateway.Push.DebounceSec)
		disp := &push.Dispatcher{
			Queue: queue, Tokens: tokenStore, Senders: senders,
			Debounce: debounce, RatePerMin: cfg.Gateway.Push.RatePerMin,
		}
		pctx, cancel := context.WithCancel(context.Background())
		pushCancel = cancel
		disp.Start(pctx)
		log.Printf("[main] push: enabled (debounce=%ds rate=%d/min include_body=%v)",
			cfg.Gateway.Push.DebounceSec, cfg.Gateway.Push.RatePerMin, cfg.Gateway.Push.IncludeBody)
	} else {
		log.Printf("[main] push: disabled (gateway.push.enabled=false)")
	}

	// --- 邮箱验证码(注册 / 找回密码 / 绑定邮箱) ---
	if userStore != nil {
		router.SetUserStore(userStore)
		var mailer gateway.Mailer
		if cfg.Gateway.Mail.Enabled {
			m, err := gateway.NewSMTPMailer(cfg.Gateway.Mail)
			if err != nil {
				log.Printf("[main] mail config invalid: %v", err)
			} else {
				mailer = m
				log.Printf("[main] mail enabled via %s:%d", cfg.Gateway.Mail.Host, cfg.Gateway.Mail.Port)
			}
		}
		if mailer == nil && cfg.Gateway.Auth.DevMode {
			mailer = gateway.LogMailer{}
			log.Printf("[main] mail disabled, verification codes are only logged (dev mode)")
		}
		if mailer != nil {
			var codes gateway.CodeStore = gateway.NewMemoryCodeStore()
			if rdb != nil {
				codes = gateway.NewRedisCodeStore(rdb)
			}
			server.SetAccountServices(mailer, codes)
		} else {
			log.Printf("[main] mail disabled: email registration, password reset and email binding are unavailable")
		}
		if cfg.AdminEmail != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := gateway.BootstrapAdmin(ctx, userStore, mailer, cfg.AdminEmail); err != nil {
				log.Printf("[main] WARNING: admin bootstrap failed: %v", err)
			}
			cancel()
		}
	}

	if consoleAPI != nil {
		adminEmail := cfg.Gateway.Console.SuperAdminEmail
		if adminEmail == "" {
			adminEmail = cfg.AdminEmail
		}
		var sendEmail func(ctx context.Context, to, subject, body string) error
		if cfg.Gateway.Mail.Enabled {
			if m, err := gateway.NewSMTPMailer(cfg.Gateway.Mail); err == nil {
				sendEmail = func(ctx context.Context, to, subject, body string) error {
					return m.Send(ctx, to, subject, body, "")
				}
			}
		}
		bootCtx, bootCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if _, bErr := consoleAPI.Bootstrap(bootCtx, console.BootstrapOptions{
			SuperAdminEmail: adminEmail,
			DefaultAppID:    cfg.Gateway.Console.DefaultAppID,
			DevMode:         cfg.Gateway.Auth.DevMode,
			SendEmail:       sendEmail,
		}); bErr != nil {
			log.Printf("[console] WARNING: bootstrap failed: %v", bErr)
		}
		bootCancel()
	}

	// 为 /health 端点注册依赖健康检查。
	if rdb != nil {
		gateway.RegisterHealthCheck("redis", func(ctx context.Context) error {
			return rdb.Ping(ctx).Err()
		})
	}
	if mysqlStore != nil {
		gateway.RegisterHealthCheck("mysql", func(ctx context.Context) error {
			return mysqlStore.Ping(ctx)
		})
	}
	if kafkaProducer != nil {
		// Kafka 生产者是可选的；健康检查报告为已启用。
		// kafka-go 的 Writer 没有 Ping 方法，因此报告为已启用，
		// 错误通过 Publish 日志暴露。
		gateway.RegisterHealthCheck("kafka", func(ctx context.Context) error {
			return nil // 已启用 = 视为健康；Publish 失败会被记录日志
		})
	}
	if ms, ok := objectStore.(*gateway.MinioStore); ok {
		gateway.RegisterHealthCheck("minio", func(ctx context.Context) error {
			return ms.Ping(ctx)
		})
	}

	return &App{
		Hub:           hub,
		Server:        server,
		Config:        cfg,
		redisClient:   rdb,
		snowLease:     snowLease,
		mysqlStore:    mysqlStore,
		kafkaProducer: kafkaProducer,
		logicClient:   logicClient,
		grpcServer:    grpcSrv,
		grpcForwarder: grpcForwarder,
		clusterMgr:    clusterMgr,
		router:        router,
		metrics:       metrics,
		serverAPI:     serverAPI,
		serverApps:    serverApps,
		appAuth:       appAuthEng,
		consoleAPI:    consoleAPI,
		webhooks:      webhooks,
		webhookDisp:   webhookDispatcher,
		grpcHandler:   grpcGW,
		pushCancel:    pushCancel,
	}, nil
}

// hubForeground 用本机 Hub 判断用户是否有设备在前台（用于跳过系统推送）。
type hubForeground struct{ hub *gateway.Hub }

func (h hubForeground) Foreground(ctx context.Context, uids []string) map[string]bool {
	out := make(map[string]bool, len(uids))
	for _, uid := range uids {
		out[uid] = h.hub.IsForeground(ctx, uid)
	}
	return out
}

func setupPushTokenStore(rdb *redis.Client, mysqlStore *repo.MySQLStore) push.TokenStore {
	var redisStore, mysqlTok push.TokenStore
	if rdb != nil {
		redisStore = push.NewRedisTokenStore(rdb)
	}
	if mysqlStore != nil {
		mysqlTok = push.NewMySQLTokenStore(mysqlStore.DB())
	}
	switch {
	case redisStore != nil && mysqlTok != nil:
		return &push.FallbackTokenStore{Primary: redisStore, Secondary: mysqlTok}
	case redisStore != nil:
		return redisStore
	case mysqlTok != nil:
		return mysqlTok
	default:
		log.Printf("[main] push: no Redis/MySQL, using in-memory token store")
		return push.NewMemoryTokenStore()
	}
}

// gatewayWorkerIDs 是网关从 Redis 租用 worker ID 的范围（logic 用 512-1023）。
// 不含配置里的固定 worker ID（网关 1、logic 2），它们只在 Redis 不可用时使用。
var gatewayWorkerIDs = snowflake.LeaseConfig{Min: 16, Max: 511}

// newSnowflake 在 Redis 可用时租用 worker ID，使滚动更新时并存的新旧实例 ID 不冲突；
// 否则使用配置的固定 worker ID（单实例）。
func newSnowflake(rdb *redis.Client, fixedID int64) (*snowflake.Generator, *snowflake.Lease, error) {
	if rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		gen, lease, err := snowflake.NewLeased(ctx, rdb, gatewayWorkerIDs)
		if err == nil {
			log.Printf("[main] snowflake worker ID %d leased from Redis", gen.WorkerID())
			return gen, lease, nil
		}
		log.Printf("[main] snowflake worker ID lease failed (%v), using configured worker ID %d", err, fixedID)
	}
	gen, err := snowflake.New(fixedID)
	if err != nil {
		return nil, nil, fmt.Errorf("snowflake: %w", err)
	}
	return gen, nil, nil
}

// Close 按依赖顺序清理应用资源。
func (app *App) Close() {
	if app.pushCancel != nil {
		app.pushCancel()
	}

	// 1. 停止后台 goroutine（DedupCache、RateLimiter）。
	if app.router != nil {
		app.router.Stop()
	}

	// 2. 停止集群管理器（从 Redis 注销，停止健康检查）。
	if app.clusterMgr != nil {
		app.clusterMgr.Stop()
	}

	// 3. 停止 gRPC 转发器（对端连接）。
	if app.grpcForwarder != nil {
		if err := app.grpcForwarder.Close(); err != nil {
			log.Printf("[main] gRPC forwarder close error: %v", err)
		}
	}

	// 4. 停止 gRPC 服务器。
	if app.grpcServer != nil {
		app.grpcServer.GracefulStop()
		log.Printf("[main] gRPC server stopped")
	}

	// 5. 停止 pprof 服务器。
	if app.pprofServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		app.pprofServer.Shutdown(ctx)
	}

	// 6. Kafka 生产者。
	if app.kafkaProducer != nil {
		if err := app.kafkaProducer.Close(); err != nil {
			log.Printf("[main] Kafka producer close error: %v", err)
		}
	}

	// 7. Logic gRPC 客户端。
	if app.logicClient != nil {
		if err := app.logicClient.Close(); err != nil {
			log.Printf("[main] Logic gRPC client close error: %v", err)
		}
	}

	// 8. 释放 snowflake worker ID 租约，再关闭 Redis。
	if app.snowLease != nil {
		app.snowLease.Close()
	}
	if app.redisClient != nil {
		if err := app.redisClient.Close(); err != nil {
			log.Printf("[main] Redis close error: %v", err)
		}
	}

	// 9. MySQL（最后 —— 其他组件可能还在使用它）。
	if app.mysqlStore != nil {
		if err := app.mysqlStore.Close(); err != nil {
			log.Printf("[main] MySQL close error: %v", err)
		}
	}
}

// Run 启动 HTTP 服务器（可选地启动 gnet TCP 服务器），阻塞直到 ctx 被取消。
func (app *App) Run(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/login", app.Server.HandleLogin)
	mux.HandleFunc("/register", app.Server.HandleRegister)
	mux.HandleFunc("/auth/email-code", app.Server.HandleEmailCode)
	mux.HandleFunc("/auth/config", app.Server.HandleAuthConfig)
	mux.HandleFunc("/password/reset", app.Server.HandlePasswordReset)
	mux.HandleFunc("/user/email", app.Server.HandleBindEmail)
	mux.HandleFunc("/user/delete", app.Server.HandleAccountDelete)
	mux.HandleFunc("/user/profile", app.Server.HandleProfile)
	mux.HandleFunc("/user/profiles", app.Server.HandleProfiles)
	mux.HandleFunc("/user/search", app.Server.HandleUserSearch)
	mux.HandleFunc("/user/block", app.Server.HandleUserBlock)
	mux.HandleFunc("/user/unblock", app.Server.HandleUserUnblock)
	mux.HandleFunc("/user/blocks", app.Server.HandleUserBlocks)
	mux.HandleFunc("/user/report", app.Server.HandleUserReport)
	mux.HandleFunc("/avatar/", app.Server.HandleAvatar)
	mux.HandleFunc("/stickers/", app.Server.HandleStickers)
	mux.HandleFunc("/online", app.Server.HandleOnlineUsers)

	// 群聊管理端点。
	mux.HandleFunc("/group/create", app.Server.HandleGroupCreate)
	mux.HandleFunc("/group/join", app.Server.HandleGroupJoin)
	mux.HandleFunc("/group/invite", app.Server.HandleGroupInvite)
	mux.HandleFunc("/group/leave", app.Server.HandleGroupLeave)
	mux.HandleFunc("/group/kick", app.Server.HandleGroupKick)
	mux.HandleFunc("/group/rename", app.Server.HandleGroupRename)
	mux.HandleFunc("/group/transfer", app.Server.HandleGroupTransfer)
	mux.HandleFunc("/group/members", app.Server.HandleGroupMembers)
	mux.HandleFunc("/group/alias", app.Server.HandleGroupAlias)
	mux.HandleFunc("/group/list", app.Server.HandleGroupList)

	// 未读数量查询。
	mux.HandleFunc("/unread", app.Server.HandleUnreadCount)

	// 文件/图片上传与下载。
	mux.HandleFunc("/upload", app.Server.HandleUpload)
	mux.HandleFunc("/file", app.Server.HandleDownload)
	mux.HandleFunc("/file/presign", app.Server.HandlePresign)
	mux.HandleFunc("/file/complete", app.Server.HandleComplete)
	app.Server.StartFileJanitor(ctx, time.Hour)

	// 消息全文搜索。
	mux.HandleFunc("/search", app.Server.HandleSearch)

	// 修改密码。
	mux.HandleFunc("/change-password", app.Server.HandleChangePassword)

	// 好友管理。
	mux.HandleFunc("/friend/request", app.Server.HandleFriendRequest)
	mux.HandleFunc("/friend/accept", app.Server.HandleFriendAccept)
	mux.HandleFunc("/friend/reject", app.Server.HandleFriendReject)
	mux.HandleFunc("/friend/remove", app.Server.HandleFriendRemove)
	mux.HandleFunc("/friend/remark", app.Server.HandleFriendRemark)
	mux.HandleFunc("/friend/list", app.Server.HandleFriendList)

	mux.HandleFunc("/device/push-token", app.Server.HandlePushToken)

	transport := app.Config.Gateway.Transport
	if transport == "" {
		transport = "websocket" // 为旧配置保持向后兼容
	}

	// 仅当 WebSocket 传输启用时挂载 /ws。
	if transport == "websocket" || transport == "both" {
		mux.HandleFunc("/ws", app.Server.HandleWS)
	}

	mux.HandleFunc("/health", app.Server.HandleHealth)

	// Prometheus 指标端点(默认开启;经 Recovery 包裹,抓取异常不会拖垮服务器)。
	if app.Config.Stability.MetricsEnabled {
		mux.Handle("/metrics", app.metrics.Handler())
	}

	// OpenAPI 文档与 Swagger UI。
	if app.Config.Stability.SwaggerEnabled {
		mux.Handle("/swagger/", openapi.Handler("/swagger/"))
	}

	if app.webhooks != nil {
		app.webhooks.Start(ctx)
		app.webhookDisp.Start(ctx)
	}

	// 接入方业务后端调用的服务端 API(app_id + HMAC / API Key)。
	if app.serverAPI != nil {
		for _, route := range app.serverAPI.Routes() {
			mux.Handle(route, app.serverAPI)
		}
		if app.serverApps != nil {
			app.serverApps.StartRefresh(ctx)
		}
	}

	// 多应用管理后台 API(/console/v1/*)与双通道校验缓存同步。
	if app.appAuth != nil {
		app.appAuth.StartSync(ctx, time.Duration(app.Config.Gateway.AppAuth.RefreshInterval))
	}
	if app.consoleAPI != nil {
		mux.Handle("/console/v1/", app.consoleAPI)
		mux.Handle("/console/", consoleui.Handler("/console/"))
	}

	// 管理员监控与管理端点。
	mux.HandleFunc("/admin/stats", app.Server.HandleAdminStats)
	mux.HandleFunc("/admin/settings", app.Server.HandleAdminSettings)
	app.Server.StartSettingsRefresh(ctx, 30*time.Second)
	mux.HandleFunc("/presence", app.Server.HandlePresence)
	app.Server.StartPresence(ctx, 30*time.Second)
	mux.HandleFunc("/admin/users", app.Server.HandleAdminUsers)
	mux.HandleFunc("/admin/users/delete", app.Server.HandleAdminUserDelete)
	mux.HandleFunc("/admin/users/create", app.Server.HandleAdminUserCreate)
	mux.HandleFunc("/admin/users/disable", app.Server.HandleAdminUserDisable)
	mux.HandleFunc("/admin/messages", app.Server.HandleAdminMessages)
	mux.HandleFunc("/admin/messages/delete", app.Server.HandleAdminMessageDelete)
	mux.HandleFunc("/admin/conversations", app.Server.HandleAdminConversations)
	mux.HandleFunc("/admin/conversations/messages", app.Server.HandleAdminConversationMessages)
	mux.HandleFunc("/admin/reports", app.Server.HandleAdminReports)
	mux.HandleFunc("/admin/reports/resolve", app.Server.HandleAdminReportResolve)

	// 使用 panic 恢复中间件包装
	handler := gateway.Recovery(mux)

	// 如果启用则启动 pprof 服务器。
	st := app.Config.Stability
	if st.PprofEnabled && st.PprofAddr != "" {
		pprofSrv := &http.Server{
			Addr:    st.PprofAddr,
			Handler: http.DefaultServeMux, // net/http/pprof 注册在 DefaultServeMux 上
		}
		app.pprofServer = pprofSrv
		go func() {
			log.Printf("[main] pprof server listening on %s", st.PprofAddr)
			if err := pprofSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[main] pprof server error: %v", err)
			}
		}()
	}

	// 如果配置了则启动 gnet TCP 服务器。
	if transport == "gnet" || transport == "both" {
		go func() {
			log.Printf("[main] gnet TCP server starting on %s", app.Config.Gateway.TCPAddr)
			if err := app.Server.StartGNet(app.Config); err != nil {
				log.Printf("[main] gnet error: %v", err)
			}
		}()
	}

	// 使用配置的超时时间构建 HTTP 服务器。
	shutdownTimeout := time.Duration(st.ShutdownTimeout)
	if shutdownTimeout <= 0 {
		shutdownTimeout = 30 * time.Second
	}
	// 应用 HTTP 超时，带零值保护（配置缺失 = 使用默认值）。
	readTimeout := time.Duration(st.HTTPReadTimeout)
	if readTimeout <= 0 {
		readTimeout = 10 * time.Second
	}
	writeTimeout := time.Duration(st.HTTPWriteTimeout)
	if writeTimeout <= 0 {
		writeTimeout = 10 * time.Second
	}
	idleTimeout := time.Duration(st.HTTPIdleTimeout)
	if idleTimeout <= 0 {
		idleTimeout = 120 * time.Second
	}
	srv := &http.Server{
		Addr:         app.Config.Gateway.HTTPAddr,
		Handler:      handler,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		log.Println("[main] shutting down...")

		// 1. 先关闭 HTTP 服务器（停止接受新的 HTTP/WS 连接）。
		httpCtx, httpCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer httpCancel()
		if err := srv.Shutdown(httpCtx); err != nil {
			log.Printf("[main] HTTP shutdown error: %v", err)
		}

		// 2. 关闭 gnet TCP 服务器（停止接受新 TCP 连接，排空现有连接）。
		if gh := app.Server.GnetHandler(); gh != nil {
			gnetCtx, gnetCancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer gnetCancel()
			if err := gh.Shutdown(gnetCtx); err != nil {
				log.Printf("[main] gnet shutdown error: %v", err)
			} else {
				log.Printf("[main] gnet server stopped")
			}
		}
	}()

	log.Printf("[main] IM Gateway starting on %s (transport=%s)", app.Config.Gateway.HTTPAddr, transport)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		// Shutdown 一开始 ListenAndServe 就返回；等进行中的请求和 TCP 连接排空后再退出
		<-shutdownDone
	}
	return err
}

func main() {
	// 结构化日志:JSON 输出到 stdout;剩余 log.Printf 经 SetOutput 同流,
	// 避免 docker 日志 stdout/stderr 分家。
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	log.SetOutput(os.Stdout)

	configPath := os.Getenv("CONFIG_PATH")
	if configPath == "" {
		configPath = "configs/config.json"
	}
	cfg, err := configs.Load(configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	app, err := NewApp(cfg)
	if err != nil {
		log.Fatalf("init app: %v", err)
	}
	defer app.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		cancel()
	}()

	if err := app.Run(ctx); err != nil && err != http.ErrServerClosed {
		log.Fatalf("[main] server error: %v", err)
	}
	log.Println("[main] server stopped")
}
