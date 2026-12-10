// Package appauth 提供多应用元数据存储与双通道准入校验引擎：
//   - 客户端通道：AppID + 客户端包名（Android / iOS / macOS / Desktop / Web Origin）
//   - 服务端通道：AppID + API Key / HMAC-SHA256 签名 + Scope
package appauth

import (
	"context"
	"errors"
)

// 角色与状态常量。
const (
	RoleSuperAdmin = "super_admin"
	RoleDeveloper  = "developer"

	ModeOff     = "off"
	ModeWarn    = "warn"
	ModeEnforce = "enforce"

	AuthModeHMAC = "hmac"
)

// 校验与存储哨兵错误。
var (
	ErrNotFound          = errors.New("not found")
	ErrAlreadyExists     = errors.New("already exists")
	ErrQuotaExceeded     = errors.New("app quota exceeded")
	ErrMissingAppID      = errors.New("missing app_id")
	ErrAppNotFound       = errors.New("app_not_found")
	ErrAppDisabled       = errors.New("app_disabled")
	ErrPackageNotAllowed = errors.New("package_not_allowed")
	ErrInvalidAPIKey     = errors.New("invalid_api_key")
	ErrAPIKeyExpired     = errors.New("api_key_expired")
	ErrScopeDenied       = errors.New("scope_denied")
	ErrAppMismatch       = errors.New("app_id_mismatch")
)

// ValidPlatform 判断是否为受支持的客户端平台。
func ValidPlatform(p string) bool {
	switch p {
	case "android", "ios", "macos", "windows", "linux", "web":
		return true
	default:
		return false
	}
}

// ConsoleUser 表示管理后台账号（超管或开发者），与 IM 终端用户表 users 隔离。
type ConsoleUser struct {
	ID                 int64  `json:"id"`
	Email              string `json:"email"`
	Nickname           string `json:"nickname"`
	PasswordHash       string `json:"-"`
	Role               string `json:"role"`   // "super_admin" | "developer"
	Status             int    `json:"status"` // 1=active, 0=disabled
	MaxApps            int    `json:"max_apps"`
	MustChangePassword bool   `json:"must_change_password"`
	TokenVersion       int64  `json:"token_version"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
}

// App 表示一个已注册的 IM 接入应用。
type App struct {
	AppID               string `json:"app_id"`
	OwnerID             int64  `json:"owner_id"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	Status              int    `json:"status"` // 1=active, 0=disabled
	AllowClientRegister bool   `json:"allow_client_register"`
	MultiDevice         string `json:"multi_device"` // "single" | "per_platform" | "unlimited"
	WebhookURL          string `json:"webhook_url"`
	WebhookSecret       string `json:"-"` // 运行时解密后的明文（不回传前端）
	WebhookSecretSet    bool   `json:"webhook_secret_set"`
	WebhookEvents       string `json:"webhook_events"`
	BeforeSendURL       string `json:"before_send_url"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

// SyncSecretFlags 根据明文字段刷新 WebhookSecretSet（仅用于前端展示"是否已设置"）。
func (a *App) SyncSecretFlags() {
	a.WebhookSecretSet = a.WebhookSecret != ""
}

// ClientIdentity 表示应用允许接入的客户端包名 / Web Origin。
type ClientIdentity struct {
	ID         int64  `json:"id"`
	AppID      string `json:"app_id"`
	Platform   string `json:"platform"`   // android | ios | macos | windows | linux | web
	Identifier string `json:"identifier"` // Bundle ID / applicationId / https://origin
	Remark     string `json:"remark"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"created_at"`
}

// APIKey 表示应用的服务端调用凭证。
type APIKey struct {
	KeyID      string `json:"key_id"`
	AppID      string `json:"app_id"`
	Name       string `json:"name"`
	AuthMode   string `json:"auth_mode"` // 固定为 "hmac"
	SecretHash string `json:"-"`         // SHA-256 hex
	Secret     string `json:"-"`         // 解密后的明文（仅供 HMAC 验签，不序列化返回）
	Scopes     string `json:"scopes"`    // 逗号分隔，如 "users,groups,messages,signals,reports"
	Enabled    bool   `json:"enabled"`
	LastUsedAt int64  `json:"last_used_at"`
	ExpiresAt  int64  `json:"expires_at"` // Unix 秒，0=永不过期
	CreatedAt  int64  `json:"created_at"`
}

// AuditLog 表示平台安全审计与拦截日志。
type AuditLog struct {
	ID        int64  `json:"id"`
	Category  string `json:"category"` // auth_reject | key_change | app_admin | user_admin
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	AppID     string `json:"app_id"`
	Target    string `json:"target"`
	Result    string `json:"result"` // ok | blocked
	Detail    string `json:"detail"`
	CreatedAt int64  `json:"created_at"`
}

// AuditFilter 用于分页查询审计日志。
type AuditFilter struct {
	Category string
	AppID    string
	Limit    int
	Offset   int
}

// Store 抽象多应用与管理后台持久化存储（支持 MySQL 与 Memory 实现）。
type Store interface {
	// Console users
	CreateConsoleUser(ctx context.Context, u *ConsoleUser) error
	GetConsoleUserByID(ctx context.Context, id int64) (*ConsoleUser, error)
	GetConsoleUserByEmail(ctx context.Context, email string) (*ConsoleUser, error)
	ListConsoleUsers(ctx context.Context) ([]*ConsoleUser, error)
	UpdateConsoleUser(ctx context.Context, u *ConsoleUser) error
	UpdateConsolePassword(ctx context.Context, id int64, passwordHash string, clearMustChange bool) error

	// Apps
	CreateApp(ctx context.Context, a *App) error
	GetApp(ctx context.Context, appID string) (*App, error)
	ListApps(ctx context.Context, ownerID int64) ([]*App, error) // ownerID <= 0 返回全部
	CountAppsByOwner(ctx context.Context, ownerID int64) (int, error)
	UpdateApp(ctx context.Context, a *App) error

	// Client identities
	AddClientIdentity(ctx context.Context, ci *ClientIdentity) error
	ListClientIdentities(ctx context.Context, appID string) ([]*ClientIdentity, error) // appID == "" 返回全部
	SetClientIdentityEnabled(ctx context.Context, appID string, id int64, enabled bool) error
	DeleteClientIdentity(ctx context.Context, appID string, id int64) error

	// API Keys
	CreateAPIKey(ctx context.Context, k *APIKey) error
	ListAPIKeys(ctx context.Context, appID string) ([]*APIKey, error) // appID == "" 返回全部
	SetAPIKeyEnabled(ctx context.Context, appID, keyID string, enabled bool) error
	DeleteAPIKey(ctx context.Context, appID, keyID string) error
	TouchAPIKeyUsed(ctx context.Context, keyID string, ts int64) error

	// Audit logs
	AppendAuditLog(ctx context.Context, l *AuditLog) error
	ListAuditLogs(ctx context.Context, f AuditFilter) ([]*AuditLog, int, error)
}
