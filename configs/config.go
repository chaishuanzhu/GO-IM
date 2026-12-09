// Package configs 定义服务器配置。
package configs

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"time"
)

// Duration 是一个 time.Duration 类型，可序列化为人类可读的字符串（例如 "30s"）。
type Duration time.Duration

// MarshalJSON 实现 json.Marshaler。
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON 实现 json.Unmarshaler。
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	dur, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(dur)
	return nil
}

// StabilityConfig 保存运行稳定性相关设置。
type StabilityConfig struct {
	MaxConnections   int      `json:"max_connections"`    // 0 = 无限制
	HTTPReadTimeout  Duration `json:"http_read_timeout"`  // 例如 "10s"
	HTTPWriteTimeout Duration `json:"http_write_timeout"` // 例如 "10s"
	HTTPIdleTimeout  Duration `json:"http_idle_timeout"`  // 例如 "120s"
	ShutdownTimeout  Duration `json:"shutdown_timeout"`   // 例如 "30s"
	PprofEnabled     bool     `json:"pprof_enabled"`      // false = 不启用调试端点
	PprofAddr        string   `json:"pprof_addr"`         // 例如 "localhost:6060"
	MetricsEnabled   bool     `json:"metrics_enabled"`    // false = 不暴露 /metrics 端点
	SwaggerEnabled   bool     `json:"swagger_enabled"`    // false = 不提供 /swagger/ 接口文档
}

// Config 汇总所有配置值。
type Config struct {
	Gateway   GatewayConfig   `json:"gateway"`
	Logic     LogicConfig     `json:"logic"`
	JWT       JWTConfig       `json:"jwt"`
	Snow      SnowConfig      `json:"snowflake"`
	Stability StabilityConfig `json:"stability"`
	AdminUIDs []string        `json:"admin_uids"` // 初始管理员用户 ID
	// AdminEmail 非空且该邮箱尚未注册时，网关启动时自动创建管理员账号（随机密码发到该邮箱，首次登录须改密码）。
	AdminEmail string `json:"admin_email"`
}

// GatewayConfig 保存网关服务器设置。
type GatewayConfig struct {
	HTTPAddr      string              `json:"http_addr"`      // 例如 ":8080"
	TCPAddr       string              `json:"tcp_addr"`       // 例如 ":8081" —— gnet TCP 监听地址
	Transport     string              `json:"transport"`      // "websocket"、"gnet" 或 "both"
	Heartbeat     Duration            `json:"heartbeat"`      // 心跳间隔
	HeartbeatFail int                 `json:"heartbeat_fail"` // 最大连续心跳失败次数
	CheckOrigin   []string            `json:"check_origin"`   // 允许的 WebSocket 来源（空 = 允许全部）
	Conn          GatewayConnConfig   `json:"conn"`           // 每连接参数
	RateLimit     RateLimitConfig     `json:"rate_limit"`     // 限流
	Redis         RedisConfig         `json:"redis"`          // Redis（Addr 为空 = 禁用）
	GNet          GNetConfig          `json:"gnet"`           // gnet TCP 设置
	MySQL         MySQLConfig         `json:"mysql"`          // MySQL（Enabled=false = 内存模式）
	Auth          AuthConfig          `json:"auth"`           // 认证设置
	Mail          MailConfig          `json:"mail"`           // 邮箱验证码 SMTP
	Kafka         KafkaConfig         `json:"kafka"`          // Kafka（Enabled=false = 直接写 MySQL）
	LogicGateway  LogicConfig         `json:"logic"`          // Gateway→Logic 的 gRPC 客户端（Addr）；与顶层 Config.Logic 不同
	Grpc          GrpcConfig          `json:"grpc"`           // 网关自身的 gRPC 服务器（用于跨网关，未来扩展）
	ObjectStorage ObjectStorageConfig `json:"object_storage"` // 用于文件/图片消息的 S3 兼容存储（RustFS）
	ServerAPI     ServerAPIConfig     `json:"server_api"`     // 接入方后端调用的服务端 API（/server/v1/*）与 webhook
	Push          PushConfig          `json:"push"`           // 离线消息 FCM / APNs（自有客户端）
	Console       ConsoleConfig       `json:"console"`        // 多应用管理后台（/console/v1/* 与 /console/ SPA）
	AppAuth       AppAuthConfig       `json:"app_auth"`       // 双通道准入校验（客户端 AppID+包名，服务端 AppID+APIKey）

	// 运行参数（之前为硬编码常量）。
	RecallWindowMs        int64    `json:"recall_window_ms"`        // 消息撤回时间窗口（毫秒），默认 120000
	HistoryDefaultLimit   int      `json:"history_default_limit"`   // 默认历史记录每页条数，默认 30
	SearchDefaultLimit    int      `json:"search_default_limit"`    // 默认搜索结果条数，默认 20
	DedupTTL              Duration `json:"dedup_ttl"`               // 去重缓存条目 TTL，默认 "5m"
	PersistConcurrency    int      `json:"persist_concurrency"`     // 已弃用：保留用于旧配置兼容
	PersistQueueSize      int      `json:"persist_queue_size"`      // 持久化任务队列容量，默认 8192
	PersistBatchSize      int      `json:"persist_batch_size"`      // 每批最大消息数，默认 200
	PersistFlushInterval  Duration `json:"persist_flush_interval"`  // 未满批次最长等待，默认 "10ms"
	PersistBatchWorkers   int      `json:"persist_batch_workers"`   // 批量写 worker 数，默认 2
	PersistEnqueueTimeout Duration `json:"persist_enqueue_timeout"` // 入队最长等待，默认 "10ms"
	PersistMaxRetries     int      `json:"persist_max_retries"`     // 批量写失败重试次数，默认 3
}

// GNetConfig 保存 gnet TCP 服务器设置。
type GNetConfig struct {
	NumEventLoops  int `json:"num_event_loops"`  // 0 = 自动（runtime.NumCPU()）
	WorkerPoolSize int `json:"worker_pool_size"` // 0 = 自动（runtime.NumCPU() * 2）
}

// MySQLConfig 保存 MySQL 连接设置。
// Enabled=false 表示 MySQL 被禁用（回退到内存模式）。
type MySQLConfig struct {
	Enabled         bool     `json:"enabled"`            // false = 内存模式
	DSN             string   `json:"dsn"`                // 例如 "im:im-dev@tcp(127.0.0.1:3306)/im?parseTime=true"
	MaxOpenConns    int      `json:"max_open_conns"`     // 默认 32
	MaxIdleConns    int      `json:"max_idle_conns"`     // 默认 16
	ConnMaxLifetime Duration `json:"conn_max_lifetime"`  // 默认 "30m"
	ConnMaxIdleTime Duration `json:"conn_max_idle_time"` // 默认 "5m"
	StartupTimeout  Duration `json:"startup_timeout"`    // 启动时等待 MySQL 就绪的时长，默认 "60s"
	// Optional=true：启动超时后网关不带持久化继续运行（/health 报 degraded）；
	// 默认 false：超时即退出，交给容器重启策略重试。
	Optional bool `json:"optional"`
}

// AuthConfig 保存认证设置。
type AuthConfig struct {
	DevMode bool `json:"dev_mode"` // true = 跳过密码校验（开发环境）
	// MultiDevice 多端登录策略："single"（默认，新登录踢掉旧连接）、
	// "per_platform"（手机 / 电脑 / 网页各一台同时在线）、"unlimited"（不限设备数）。
	MultiDevice string `json:"multi_device"`
	// DisableRegistration 为 true 时关闭自助注册，账号只能由管理员添加。
	// 与 MultiDevice 一样只是默认值：管理后台改过之后以数据库中的设置为准。
	DisableRegistration bool `json:"disable_registration"`
}

// MailConfig 保存发送邮箱验证码用的 SMTP 设置。
// Enabled=false 时开发模式下验证码只写入日志；生产模式下邮箱注册、找回密码与绑定邮箱不可用。
// Password 可由环境变量 GOIM_MAIL_PASSWORD 覆盖，避免写进配置文件。
type MailConfig struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`     // 例如 "smtp.exmail.qq.com"
	Port     int    `json:"port"`     // 465 = 隐式 TLS；其他端口使用 STARTTLS
	Username string `json:"username"` // SMTP 登录账号，通常即发件地址
	Password string `json:"password"`
	From     string `json:"from"` // 发件人，例如 "GO-IM <no_reply@example.com>"；空 = Username
}

// KafkaConfig 保存 Kafka 生产者设置。
// Enabled=false 表示 Kafka 被禁用（直接写 MySQL）。
type KafkaConfig struct {
	Enabled bool     `json:"enabled"` // false = 直接写 MySQL 或同步写入
	Brokers []string `json:"brokers"` // 例如 ["localhost:9092"]
	Topic   string   `json:"topic"`   // 例如 "im.message.persist"
}

// LogicConfig 保存 Logic 服务的连接与服务器设置。
// 当 MySQL/Kafka 字段为空时，Logic 服务会回退到
// gateway.mysql 和 gateway.kafka 以保持向后兼容。
type LogicConfig struct {
	Addr       string      `json:"addr"`        // Gateway→Logic 的 gRPC 地址；空 = 使用本地 MessageStore
	ListenAddr string      `json:"listen_addr"` // Logic 服务自身的 gRPC 绑定地址；空 = ":50051"
	MySQL      MySQLConfig `json:"mysql"`       // Logic 自身的 MySQL 配置（回退到 gateway.mysql）
	Kafka      KafkaConfig `json:"kafka"`       // Logic 自身的 Kafka 配置（回退到 gateway.kafka）
	Redis      RedisConfig `json:"redis"`       // Logic 自身的 Redis（租用 snowflake worker ID；回退到 gateway.redis）
	WorkerID   int64       `json:"worker_id"`   // 用于群组 ID 的 Snowflake worker ID；Redis 不可用时使用，默认 2（网关使用 1）
}

// ObjectStorageConfig 保存文件/图片消息的对象存储（S3 兼容，默认 RustFS）设置。
// Enabled=false 表示回退到内存模式（不持久化）。
type ObjectStorageConfig struct {
	Enabled   bool   `json:"enabled"`    // false = 回退到内存模式
	Endpoint  string `json:"endpoint"`   // 例如 "localhost:9000"
	AccessKey string `json:"access_key"` // S3 访问密钥
	SecretKey string `json:"secret_key"` // S3 密钥
	Bucket    string `json:"bucket"`     // 默认 "im-files"
	UseSSL    bool   `json:"use_ssl"`    // 默认 false（开发环境）
	MaxUpload int64  `json:"max_upload"` // 客户端直传对象存储的单文件上限（字节），默认 100 MB

	// 客户端直传：网关签发预签名 URL，文件不经过网关。
	// PublicEndpoint 为客户端可访问的对象存储地址（如 "https://oss.example.com"），
	// 预签名 URL 按它签名；为空则不提供直传，客户端回退到 POST /upload。
	PublicEndpoint     string   `json:"public_endpoint"`
	Region             string   `json:"region"`               // 签名用区域，默认 "us-east-1"
	CORSAllowedOrigins []string `json:"cors_allowed_origins"` // 启动时写入桶 CORS（Web 端跨域直传需要）；空 = 不修改
	PresignUploadTTL   Duration `json:"presign_upload_ttl"`   // 上传 URL 有效期，默认 15m
	PresignDownloadTTL Duration `json:"presign_download_ttl"` // 下载 URL 有效期，默认 1h
	LegacyMaxUpload    int64    `json:"legacy_max_upload"`    // 经网关中转的 POST /upload 上限（字节），默认 10 MB
}

// ServerAPIConfig 配置接入 IM 的业务后端。Apps 为空 = 不提供 /server/v1/*。
type ServerAPIConfig struct {
	Apps []ServerAppConfig `json:"apps"`
	// MaxTokenTTL 限制 users/token 可申请的最长有效期，默认等于 jwt.expiration。
	MaxTokenTTL Duration `json:"max_token_ttl"`
}

// ServerAppConfig 是一个接入方。Secret 与 WebhookSecret 建议用环境变量
// GOIM_APP_<APP_ID>_SECRET / GOIM_APP_<APP_ID>_WEBHOOK_SECRET 提供（APP_ID 大写，非字母数字换成 _）。
type ServerAppConfig struct {
	AppID         string `json:"app_id"`
	Secret        string `json:"secret,omitempty"`
	WebhookURL    string `json:"webhook_url"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
	// WebhookEvents 为空 = 订阅全部事件。
	WebhookEvents []string `json:"webhook_events"`
	// BeforeSendURL 非空时，用户发消息前同步回调该地址，可拒绝消息；超时或出错放行。
	BeforeSendURL     string   `json:"before_send_url"`
	BeforeSendTimeout Duration `json:"before_send_timeout"` // 默认 "500ms"
}

// GrpcConfig 保存网关自身的 gRPC 服务器设置，用于跨网关转发。
// 当 Addr 非空且设置了 NodeID 时，网关会启动 gRPC 服务器
// 并加入多节点哈希环，实现跨节点消息投递。
type GrpcConfig struct {
	Addr               string            `json:"addr"`                 // 例如 ":50050" —— 空 = 禁用
	NodeID             string            `json:"node_id"`              // 该网关的唯一 ID，例如 "gw-1"
	PeerAddrs          map[string]string `json:"peer_addrs"`           // 对端节点 nodeID → gRPC 地址，例如 {"gw-2": "localhost:50051"}
	ForwardDialTimeout Duration          `json:"forward_dial_timeout"` // gRPC 转发器拨号超时，默认 "3s"
	ForwardRPCTimeout  Duration          `json:"forward_rpc_timeout"`  // gRPC 转发器 RPC 超时，默认 "2s"
	Discovery          DiscoveryConfig   `json:"discovery"`            // 服务发现与健康检查
}

// DiscoveryConfig 保存多网关集群的服务发现与健康检查设置。
// 当 Mode 为 "redis" 时，网关使用 Redis 进行对端发现，而不是静态 peer_addrs。
// 当 Mode 为空或 "static" 时，直接使用 peer_addrs（静态环）。
type DiscoveryConfig struct {
	Mode           string   `json:"mode"`            // "" 或 "static" = 静态 peer_addrs；"redis" = Redis 发现
	RedisKey       string   `json:"redis_key"`       // 节点注册表的 Redis 哈希键，默认 "im:gateway:nodes"
	TTL            Duration `json:"ttl"`             // 心跳 TTL，默认 "15s"
	HealthInterval Duration `json:"health_interval"` // 健康检查间隔，默认 "5s"
}

// GatewayConnConfig 保存每连接 WebSocket 参数。
type GatewayConnConfig struct {
	PongWait       Duration `json:"pong_wait"`        // pong 超时
	PingPeriod     Duration `json:"ping_period"`      // ping 间隔
	MaxMsgSize     int64    `json:"max_msg_size"`     // 最大入站消息大小
	SendBufSize    int      `json:"send_buf_size"`    // 出站通道容量
	OfflineMaxSize int      `json:"offline_max_size"` // 每个用户的最大离线消息数
}

// RateLimitConfig 保存每用户限流设置。
type RateLimitConfig struct {
	Enabled         bool     `json:"enabled"`          // false = 禁用限流
	Rate            int      `json:"rate"`             // 每秒消息数（令牌补充速率）
	Burst           int      `json:"burst"`            // 最大突发量（桶容量）
	CleanupInterval Duration `json:"cleanup_interval"` // 过期桶清理间隔，默认 "5m"
}

// JWTConfig 保存 JWT 设置。
type JWTConfig struct {
	Secret     string   `json:"secret"`
	Expiration Duration `json:"expiration"`
}

// RedisConfig 保存 Redis 连接设置。
// Addr 为空表示 Redis 被禁用（回退到内存模式）。
type RedisConfig struct {
	Addr     string `json:"addr"`     // 例如 "localhost:6379" —— 空 = 禁用
	Password string `json:"password"` // 无需认证时为空
	DB       int    `json:"db"`       // Redis 数据库编号，默认 0
}

// SnowConfig 保存 snowflake ID 生成器设置。
type SnowConfig struct {
	WorkerID int64 `json:"worker_id"`
}

// PushConfig 离线推送（FCM + APNs）。密钥只走环境变量 GOIM_FCM_CREDENTIALS[_FILE]、GOIM_APNS_P12[_FILE]。
type PushConfig struct {
	Enabled        bool   `json:"enabled"`        // 默认 false
	IncludeBody    bool   `json:"include_body"`   // true = 推送正文带文本摘要；默认 false
	DebounceSec    int    `json:"debounce_sec"`   // 同会话折叠秒数，默认 30
	RatePerMin     int    `json:"rate_per_min"`   // 每用户每分钟推送上限，默认 60
	FCMProjectID   string `json:"fcm_project_id"` // 可空，从服务账号 JSON 读
	APNsTopic      string `json:"apns_topic"`     // iOS bundle id
	APNsProduction bool   `json:"apns_production"`
}

// Default 返回带有合理默认值的 Config。
func Default() *Config {
	return &Config{
		Gateway: GatewayConfig{
			HTTPAddr:      ":8080",
			TCPAddr:       ":8081",
			Transport:     "websocket", // 默认为 websocket 以保持向后兼容
			Heartbeat:     Duration(30 * time.Second),
			HeartbeatFail: 3,
			Conn: GatewayConnConfig{
				PongWait:       Duration(60 * time.Second),
				PingPeriod:     Duration(54 * time.Second),
				MaxMsgSize:     65536, // protobuf 二进制消息需要更大余量
				SendBufSize:    256,
				OfflineMaxSize: 1000,
			},
			RateLimit: RateLimitConfig{
				Enabled:         true,
				Rate:            10,
				Burst:           20,
				CleanupInterval: Duration(5 * time.Minute),
			},
			GNet: GNetConfig{
				NumEventLoops:  0, // 自动（runtime.NumCPU()）
				WorkerPoolSize: 0, // 自动（runtime.NumCPU() * 2）
			},
			MySQL: MySQLConfig{
				Enabled:         false, // 默认使用内存模式
				DSN:             "im:im-dev@tcp(127.0.0.1:3307)/im?parseTime=true&charset=utf8mb4",
				MaxOpenConns:    32,
				MaxIdleConns:    16,
				ConnMaxLifetime: Duration(30 * time.Minute),
				ConnMaxIdleTime: Duration(5 * time.Minute),
				StartupTimeout:  Duration(60 * time.Second),
			},
			Auth: AuthConfig{
				DevMode: true, // 开发环境跳过密码
			},
			Kafka: KafkaConfig{
				Enabled: false, // 默认直接写 MySQL / 同步写入
				Brokers: []string{"localhost:9092"},
				Topic:   "im.message.persist",
			},
			LogicGateway: LogicConfig{
				Addr:       "",            // 空 = 使用本地 MessageStore
				ListenAddr: "",            // 空 = ":50051"
				MySQL:      MySQLConfig{}, // 空 → 回退到 gateway.mysql
				Kafka:      KafkaConfig{}, // 空 → 回退到 gateway.kafka
				WorkerID:   2,             // 群组 ID 的 snowflake worker（网关使用 1）
			},
			Grpc: GrpcConfig{
				Addr:               "", // 空 = 禁用（单节点模式）
				NodeID:             "",
				PeerAddrs:          nil,
				ForwardDialTimeout: Duration(3 * time.Second),
				ForwardRPCTimeout:  Duration(2 * time.Second),
				Discovery: DiscoveryConfig{
					Mode:           "", // "static" —— 使用 peer_addrs
					RedisKey:       "im:gateway:node:",
					TTL:            Duration(15 * time.Second),
					HealthInterval: Duration(5 * time.Second),
				},
			},
			ObjectStorage: ObjectStorageConfig{
				Enabled:            false, // 默认使用内存模式（无需 Docker）
				Endpoint:           "localhost:9000",
				AccessKey:          "rustfsadmin",
				SecretKey:          "rustfsadmin",
				Bucket:             "im-files",
				UseSSL:             false,
				MaxUpload:          100 * 1024 * 1024,
				Region:             "us-east-1",
				PresignUploadTTL:   Duration(15 * time.Minute),
				PresignDownloadTTL: Duration(time.Hour),
				LegacyMaxUpload:    10 * 1024 * 1024,
			},
			Push: PushConfig{
				Enabled:     false,
				IncludeBody: false,
				DebounceSec: 30,
				RatePerMin:  60,
			},
			Console: ConsoleConfig{
				Enabled:      true,
				DefaultAppID: "app_goim_official",
			},
			AppAuth: AppAuthConfig{
				Mode:            "off",
				RefreshInterval: Duration(15 * time.Second),
			},

			// 运行参数。
			RecallWindowMs:        120_000,
			HistoryDefaultLimit:   30,
			SearchDefaultLimit:    20,
			DedupTTL:              Duration(5 * time.Minute),
			PersistConcurrency:    64,
			PersistQueueSize:      8192,
			PersistBatchSize:      200,
			PersistFlushInterval:  Duration(10 * time.Millisecond),
			PersistBatchWorkers:   2,
			PersistEnqueueTimeout: Duration(10 * time.Millisecond),
			PersistMaxRetries:     3,
		},
		JWT: JWTConfig{
			Secret:     "change-me-in-production",
			Expiration: Duration(7 * 24 * time.Hour),
		},
		Snow: SnowConfig{
			WorkerID: 1,
		},
		Stability: StabilityConfig{
			MaxConnections:   0, // 无限制
			HTTPReadTimeout:  Duration(10 * time.Second),
			HTTPWriteTimeout: Duration(10 * time.Second),
			HTTPIdleTimeout:  Duration(120 * time.Second),
			ShutdownTimeout:  Duration(30 * time.Second),
			PprofEnabled:     false,
			PprofAddr:        "localhost:6060",
			MetricsEnabled:   true,
			SwaggerEnabled:   true,
		},
		AdminUIDs: []string{},
	}
}

// Load 读取 JSON 配置文件，文件不存在时回退到默认值。
func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
		log.Printf("[config] no config file at %s, using defaults", path)
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
	}
	if pw := os.Getenv("GOIM_MAIL_PASSWORD"); pw != "" {
		cfg.Gateway.Mail.Password = pw
	}
	if mk := os.Getenv("GOIM_CONSOLE_MASTER_KEY"); mk != "" {
		cfg.Gateway.Console.MasterKey = mk
	}
	if cs := os.Getenv("GOIM_CONSOLE_JWT_SECRET"); cs != "" {
		cfg.Gateway.Console.JWTSecret = cs
	}
	applyServerAPIEnv(&cfg.Gateway.ServerAPI)
	return cfg, nil
}

// ConsoleConfig 保存多应用管理后台配置（/console/v1/* 与 /console/ 静态前端）。
type ConsoleConfig struct {
	Enabled         bool   `json:"enabled"`           // 默认 true
	JWTSecret       string `json:"jwt_secret"`        // 后台独立 JWT 密钥；为空时由 jwt.secret 派生
	SuperAdminEmail string `json:"super_admin_email"` // 首次启动自动创建超管账号；为空时复用顶层 admin_email
	MasterKey       string `json:"master_key"`        // 加密存储 API Key / Webhook Secret 的主密钥（建议用 GOIM_CONSOLE_MASTER_KEY）
	DefaultAppID    string `json:"default_app_id"`    // 自动初始化的默认官方应用 ID，默认 "app_goim_official"
}

// AppAuthConfig 保存多应用双通道准入校验配置。
type AppAuthConfig struct {
	// Mode 控制客户端 AppID+包名校验行为："off"（关闭，默认兼容旧部署）、"warn"（仅记录审计日志）、"enforce"（严格拒绝）。
	Mode            string   `json:"mode"`
	RefreshInterval Duration `json:"refresh_interval"` // 内存快照兜底刷新周期，默认 "15s"
}

// envID 把 ID 转成环境变量名片段：大写，非字母数字换成 _。
func envID(id string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, id))
}

// applyServerAPIEnv 用环境变量覆盖接入方密钥。
func applyServerAPIEnv(c *ServerAPIConfig) {
	for i := range c.Apps {
		id := envID(c.Apps[i].AppID)
		if v := os.Getenv("GOIM_APP_" + id + "_SECRET"); v != "" {
			c.Apps[i].Secret = v
		}
		if v := os.Getenv("GOIM_APP_" + id + "_WEBHOOK_SECRET"); v != "" {
			c.Apps[i].WebhookSecret = v
		}
	}
}
