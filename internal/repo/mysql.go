package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/im/api/proto"
)

// 编译期接口合规性检查。
var (
	_ UserStore         = (*MySQLStore)(nil)
	_ MessageStore      = (*MySQLStore)(nil)
	_ BatchMessageStore = (*MySQLStore)(nil)
	_ FriendStore       = (*MySQLStore)(nil)
)

// MySQLStore 基于 MySQL 实现 UserStore 与 MessageStore。
type MySQLStore struct {
	db          *sql.DB
	uidAppCache sync.Map // uid -> app_id 轻量只读缓存（用户所属应用不可变）
}

func (s *MySQLStore) resolveUserAppID(ctx context.Context, uid string) string {
	if uid == "" {
		return DefaultAppID
	}
	if strings.HasPrefix(uid, "sys:") && len(uid) > 4 {
		return uid[4:]
	}
	if v, ok := s.uidAppCache.Load(uid); ok {
		return v.(string)
	}
	var appID string
	if err := s.db.QueryRowContext(ctx, "SELECT app_id FROM users WHERE uid = ?", uid).Scan(&appID); err == nil && appID != "" {
		appID = normalizeAppID(appID)
		s.uidAppCache.Store(uid, appID)
		return appID
	}
	return DefaultAppID
}

// MySQLPoolConfig 控制 database/sql 连接池。
type MySQLPoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultMySQLPoolConfig 返回适合批量写与 API 查询共享的默认连接池设置。
func DefaultMySQLPoolConfig() MySQLPoolConfig {
	return MySQLPoolConfig{
		MaxOpenConns:    32,
		MaxIdleConns:    16,
		ConnMaxLifetime: 30 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
	}
}

// RedactDSN 返回不含密码的 DSN 描述（user@addr/db），用于日志。
func RedactDSN(dsn string) string {
	c, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "(unparseable dsn)"
	}
	return fmt.Sprintf("%s@%s(%s)/%s", c.User, c.Net, c.Addr, c.DBName)
}

// NewMySQLStore 打开 MySQL 连接，验证连接并创建表。
// 调用方负责通过 Close() 关闭存储。
func NewMySQLStore(dsn string) (*MySQLStore, error) {
	return NewMySQLStoreWithPool(dsn, DefaultMySQLPoolConfig())
}

// NewMySQLStoreWithPool 使用指定连接池设置创建 MySQLStore。
func NewMySQLStoreWithPool(dsn string, pool MySQLPoolConfig) (*MySQLStore, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("mysql open: %w", err)
	}

	defaults := DefaultMySQLPoolConfig()
	if pool.MaxOpenConns <= 0 {
		pool.MaxOpenConns = defaults.MaxOpenConns
	}
	if pool.MaxIdleConns <= 0 {
		pool.MaxIdleConns = defaults.MaxIdleConns
	}
	if pool.MaxIdleConns > pool.MaxOpenConns {
		pool.MaxIdleConns = pool.MaxOpenConns
	}
	if pool.ConnMaxLifetime <= 0 {
		pool.ConnMaxLifetime = defaults.ConnMaxLifetime
	}
	if pool.ConnMaxIdleTime <= 0 {
		pool.ConnMaxIdleTime = defaults.ConnMaxIdleTime
	}
	db.SetMaxOpenConns(pool.MaxOpenConns)
	db.SetMaxIdleConns(pool.MaxIdleConns)
	db.SetConnMaxLifetime(pool.ConnMaxLifetime)
	db.SetConnMaxIdleTime(pool.ConnMaxIdleTime)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("mysql ping: %w", err)
	}

	s := &MySQLStore{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("mysql migrate: %w", err)
	}

	log.Printf("[mysql] connected and migrated")
	return s, nil
}

// mysqlRetryInterval 是 ConnectMySQLWithRetry 两次尝试之间的间隔。
var mysqlRetryInterval = 2 * time.Second

// ConnectMySQLWithRetry 在 timeout 内反复尝试 NewMySQLStoreWithPool，
// 应对主机重启后容器同时拉起、MySQL 尚未就绪的情况。timeout <= 0 只尝试一次。
func ConnectMySQLWithRetry(dsn string, pool MySQLPoolConfig, timeout time.Duration) (*MySQLStore, error) {
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		s, err := NewMySQLStoreWithPool(dsn, pool)
		if err == nil {
			return s, nil
		}
		if time.Now().Add(mysqlRetryInterval).After(deadline) {
			return nil, fmt.Errorf("after %d attempts: %w", attempt, err)
		}
		log.Printf("[mysql] connect attempt %d failed (%v), retrying in %s", attempt, err, mysqlRetryInterval)
		time.Sleep(mysqlRetryInterval)
	}
}

// DB 返回底层的 *sql.DB，供共享同一连接池的其他 MySQL 存储
// （例如 MySQLGroupStore）使用。
func (s *MySQLStore) DB() *sql.DB {
	return s.db
}

// Ping 检查数据库连接的健康状况。
func (s *MySQLStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Close 释放数据库连接池。
func (s *MySQLStore) Close() error {
	return s.db.Close()
}

// migrate 在表不存在时创建表。
func (s *MySQLStore) migrate() error {
	userTable := `
	CREATE TABLE IF NOT EXISTS users (
		uid           VARCHAR(64)  PRIMARY KEY,
		nickname      VARCHAR(128) NOT NULL,
		password_hash VARCHAR(256) NOT NULL DEFAULT '',
		created_at    BIGINT       NOT NULL
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// 本地登录凭据表（与 users 解耦）：仅自有邮箱/密码登录体系使用，(app_id, email) 联合唯一。
	userCredsTable := `
	CREATE TABLE IF NOT EXISTS user_credentials (
		uid                  VARCHAR(64)  NOT NULL PRIMARY KEY,
		app_id               VARCHAR(64)  NOT NULL,
		email                VARCHAR(255) NULL,
		password_hash        VARCHAR(256) NOT NULL DEFAULT '',
		role                 VARCHAR(16)  NOT NULL DEFAULT 'user',
		must_change_password TINYINT      NOT NULL DEFAULT 0,
		created_at           BIGINT       NOT NULL,
		updated_at           BIGINT       NOT NULL DEFAULT 0,
		UNIQUE KEY uk_cred_app_email (app_id, email),
		INDEX idx_cred_app (app_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// 自增 UID 发号器：每次注册插入一行取自增值作为 UID，起始 100000。
	uidSeqTable := `
	CREATE TABLE IF NOT EXISTS uid_seq (
		id BIGINT AUTO_INCREMENT PRIMARY KEY
	) ENGINE=InnoDB AUTO_INCREMENT=100000;`

	msgTable := `
	CREATE TABLE IF NOT EXISTS messages (
		msg_id    BIGINT       PRIMARY KEY,
		seq       BIGINT       NOT NULL DEFAULT 0,
		cmd       INT          NOT NULL DEFAULT 1,
		from_uid  VARCHAR(64)  NOT NULL,
		to_uid    VARCHAR(64)  NOT NULL,
		chat_type INT          NOT NULL DEFAULT 1,
		msg_type  INT          NOT NULL DEFAULT 1,
		content   TEXT         NOT NULL,
		timestamp BIGINT       NOT NULL,
		need_ack  TINYINT      NOT NULL DEFAULT 0,
		recalled  TINYINT      NOT NULL DEFAULT 0,
		INDEX idx_from_to_ts (from_uid, to_uid, timestamp),
		INDEX idx_to_ts (to_uid, timestamp)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	groupTable := `
		CREATE TABLE IF NOT EXISTS ` + "`groups`" + ` (
			id          VARCHAR(64)  PRIMARY KEY,
			name        VARCHAR(256) NOT NULL,
			owner_uid   VARCHAR(64)  NOT NULL,
			kind        VARCHAR(16)  NOT NULL DEFAULT '',
			created_at  BIGINT       NOT NULL,
			INDEX idx_owner (owner_uid)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	groupMembersTable := `
		CREATE TABLE IF NOT EXISTS group_members (
			group_id    VARCHAR(64)  NOT NULL,
			uid         VARCHAR(64)  NOT NULL,
			joined_at   BIGINT       NOT NULL,
			PRIMARY KEY (group_id, uid),
			INDEX idx_member_uid (uid)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	unreadTable := `
		CREATE TABLE IF NOT EXISTS unread (
			uid   VARCHAR(64) NOT NULL,
			peer  VARCHAR(64) NOT NULL,
			count BIGINT      NOT NULL DEFAULT 0,
			PRIMARY KEY (uid, peer)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	friendsTable := `
		CREATE TABLE IF NOT EXISTS friends (
			id         BIGINT AUTO_INCREMENT PRIMARY KEY,
			uid        VARCHAR(64) NOT NULL,
			friend_uid VARCHAR(64) NOT NULL,
			status     TINYINT     NOT NULL DEFAULT 0,
			created_at BIGINT      NOT NULL,
			updated_at BIGINT      NOT NULL,
			UNIQUE KEY uk_friendship (uid, friend_uid),
			INDEX idx_uid_status (uid, status),
			INDEX idx_friend_status (friend_uid, status)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	filesTable := `
		CREATE TABLE IF NOT EXISTS files (
			file_id    BIGINT       PRIMARY KEY,
			owner_uid  VARCHAR(64)  NOT NULL,
			name       VARCHAR(255) NOT NULL,
			size       BIGINT       NOT NULL,
			mime       VARCHAR(128) NOT NULL,
			width      INT          NOT NULL DEFAULT 0,
			height     INT          NOT NULL DEFAULT 0,
			has_thumb  TINYINT      NOT NULL DEFAULT 0,
			status     TINYINT      NOT NULL DEFAULT 0,
			created_at BIGINT       NOT NULL,
			INDEX idx_status_created (status, created_at)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	fileRefsTable := `
		CREATE TABLE IF NOT EXISTS file_refs (
			file_id  BIGINT       NOT NULL,
			conv_key VARCHAR(160) NOT NULL,
			PRIMARY KEY (file_id, conv_key)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// 管理后台可改的系统设置（多端登录策略、是否开放注册），各网关定时读取。
	settingsTable := `
		CREATE TABLE IF NOT EXISTS system_settings (
			k          VARCHAR(64)  PRIMARY KEY,
			v          VARCHAR(255) NOT NULL,
			updated_at BIGINT       NOT NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// 好友请求记录：每次发起一行，处理后更新状态；删除好友不影响，供「新的朋友」展示历史。
	friendRequestsTable := `
		CREATE TABLE IF NOT EXISTS friend_requests (
			id         BIGINT AUTO_INCREMENT PRIMARY KEY,
			from_uid   VARCHAR(64) NOT NULL,
			to_uid     VARCHAR(64) NOT NULL,
			status     TINYINT     NOT NULL DEFAULT 0,
			created_at BIGINT      NOT NULL,
			updated_at BIGINT      NOT NULL,
			INDEX idx_from (from_uid, created_at),
			INDEX idx_to (to_uid, created_at)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// 好友备注：每个用户给自己的好友单独设置，(uid, friend_uid) 即「uid 给 friend_uid 的备注」。
	friendRemarksTable := `
		CREATE TABLE IF NOT EXISTS friend_remarks (
			uid        VARCHAR(64)  NOT NULL,
			friend_uid VARCHAR(64)  NOT NULL,
			remark     VARCHAR(128) NOT NULL,
			updated_at BIGINT       NOT NULL,
			PRIMARY KEY (uid, friend_uid)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	// FCM / APNs 设备推送令牌（自有客户端离线通知）。
	pushTokensTable := `
		CREATE TABLE IF NOT EXISTS user_push_tokens (
			uid        VARCHAR(64)  NOT NULL,
			device_id  VARCHAR(64)  NOT NULL,
			provider   VARCHAR(16)  NOT NULL,
			platform   VARCHAR(16)  NOT NULL,
			token      TEXT         NOT NULL,
			updated_at BIGINT       NOT NULL,
			PRIMARY KEY (uid, device_id),
			INDEX idx_push_uid (uid)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`

	for _, ddl := range []string{userTable, userCredsTable, uidSeqTable, msgTable, groupTable, groupMembersTable, unreadTable, friendsTable, friendRequestsTable, friendRemarksTable, filesTable, fileRefsTable, settingsTable, pushTokensTable} {
		if _, err := s.db.Exec(ddl); err != nil {
			return fmt.Errorf("exec ddl: %w", err)
		}
	}

	// 为消息搜索添加 FULLTEXT 索引（尽力而为）。
	ftsDDL := `ALTER TABLE messages ADD FULLTEXT INDEX ft_content (content) WITH PARSER ngram`
	if _, err := s.db.Exec(ftsDDL); err != nil {
		// MySQL 错误 1061 = 索引名重复 —— 可以安全忽略。
		// 错误 1128/1214 = 不支持 ngram 解析器或其他 schema 问题 —— 记录为警告。
		if strings.Contains(err.Error(), "Error 1061") {
			log.Printf("[mysql] FULLTEXT index already exists (this is OK)")
		} else {
			log.Printf("[mysql] WARNING: FULLTEXT index creation failed (search may not work): %v", err)
		}
	}

	// 为现有数据库添加 recalled 列（尽力而为的迁移）。
	recallDDL := `ALTER TABLE messages ADD COLUMN recalled TINYINT NOT NULL DEFAULT 0`
	if _, err := s.db.Exec(recallDDL); err != nil {
		if strings.Contains(err.Error(), "Error 1060") {
			log.Printf("[mysql] recalled column already exists (this is OK)")
		} else {
			log.Printf("[mysql] WARNING: recall column migration failed (recall may not work): %v", err)
		}
	}

	// 为管理员用户添加 role 列（尽力而为的迁移）。
	roleDDL := `ALTER TABLE users ADD COLUMN role VARCHAR(16) NOT NULL DEFAULT 'user'`
	if _, err := s.db.Exec(roleDDL); err != nil {
		if strings.Contains(err.Error(), "Error 1060") {
			log.Printf("[mysql] role column already exists (this is OK)")
		} else {
			log.Printf("[mysql] WARNING: role column migration failed: %v", err)
		}
	}

	// 添加 is_disabled 列用于禁用用户（尽力而为的迁移）。
	disabledDDL := `ALTER TABLE users ADD COLUMN is_disabled TINYINT NOT NULL DEFAULT 0`
	if _, err := s.db.Exec(disabledDDL); err != nil {
		if strings.Contains(err.Error(), "Error 1060") {
			log.Printf("[mysql] is_disabled column already exists (this is OK)")
		} else {
			log.Printf("[mysql] WARNING: is_disabled column migration failed: %v", err)
		}
	}

	// 记录表为空时（首次升级）用现有好友关系 / 请求回填。
	if _, err := s.db.Exec(`
		INSERT INTO friend_requests (from_uid, to_uid, status, created_at, updated_at)
		SELECT uid, friend_uid, status, created_at, updated_at FROM friends
		WHERE NOT EXISTS (SELECT 1 FROM friend_requests)`); err != nil {
		log.Printf("[mysql] WARNING: friend request backfill failed: %v", err)
	}

	return s.migrateProfile()
}

// migrateProfile 把 username 列改名为 nickname，并加入邮箱、头像与资料修改时间。
// Gateway 与 Logic 可能同时迁移，已完成的步骤（列 / 索引已存在、旧列已改名）直接跳过。
func (s *MySQLStore) migrateProfile() error {
	steps := []struct {
		ddl     string
		skipped []uint16
	}{
		{"ALTER TABLE users CHANGE COLUMN username nickname VARCHAR(128) NOT NULL", []uint16{errBadField}},
		{"ALTER TABLE users ADD COLUMN email VARCHAR(255) NULL", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN avatar_file_id BIGINT NOT NULL DEFAULT 0", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN updated_at BIGINT NOT NULL DEFAULT 0", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD INDEX idx_nickname (nickname)", []uint16{errDupKeyName}},
		{"ALTER TABLE files ADD COLUMN is_avatar TINYINT NOT NULL DEFAULT 0", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN must_change_password TINYINT NOT NULL DEFAULT 0", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN signature VARCHAR(255) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE group_members ADD COLUMN alias VARCHAR(128) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN external_id VARCHAR(128) NULL", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN token_version BIGINT NOT NULL DEFAULT 0", []uint16{errDupFieldName}},
		{"ALTER TABLE users ADD COLUMN app_id VARCHAR(64) NOT NULL DEFAULT 'app_goim_official'", []uint16{errDupFieldName}},
		{"ALTER TABLE users MODIFY COLUMN password_hash VARCHAR(256) NOT NULL DEFAULT ''", nil},
		{"ALTER TABLE users ADD INDEX idx_users_app_created (app_id, created_at)", []uint16{errDupKeyName}},
		// P1 业务表多应用租户列
		{"ALTER TABLE `groups` ADD COLUMN kind VARCHAR(16) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE `groups` ADD COLUMN app_id VARCHAR(64) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE `groups` ADD INDEX idx_groups_app_created (app_id, created_at)", []uint16{errDupKeyName}},
		{"ALTER TABLE messages ADD COLUMN app_id VARCHAR(64) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE messages ADD INDEX idx_messages_app_ts (app_id, timestamp)", []uint16{errDupKeyName}},
		{"ALTER TABLE files ADD COLUMN app_id VARCHAR(64) NOT NULL DEFAULT ''", []uint16{errDupFieldName}},
		{"ALTER TABLE files ADD INDEX idx_files_app_created (app_id, created_at)", []uint16{errDupKeyName}},
		// 清理旧的全局唯一索引，换为多应用联合唯一索引 (app_id, external_id)
		{"ALTER TABLE users DROP INDEX uk_email", []uint16{errCantDropKey}},
		{"ALTER TABLE users DROP INDEX uk_external_id", []uint16{errCantDropKey}},
		{"ALTER TABLE users ADD UNIQUE INDEX uk_app_external_id (app_id, external_id)", []uint16{errDupKeyName}},
	}
	for _, step := range steps {
		if _, err := s.db.Exec(step.ddl); err != nil && !isMySQLError(err, step.skipped...) {
			return fmt.Errorf("%s: %w", step.ddl, err)
		}
	}
	// 1. 补齐存量用户的 app_id（带 <app_id>:<ext> 前缀的按前缀归属并剥离前缀，其余归属官方默认应用）。
	if _, err := s.db.Exec("UPDATE users SET app_id = SUBSTRING_INDEX(external_id, ':', 1) WHERE (app_id = '' OR app_id = 'app_default') AND external_id IS NOT NULL AND external_id LIKE '%:%'"); err != nil {
		return fmt.Errorf("backfill users.app_id from external_id: %w", err)
	}
	if _, err := s.db.Exec("UPDATE users SET app_id = 'app_goim_official' WHERE app_id = '' OR app_id = 'app_default'"); err != nil {
		return fmt.Errorf("backfill default users.app_id: %w", err)
	}
	// 2. 将存量 users 表中的本地登录凭据幂等迁移至 user_credentials（不覆盖已存在的凭据行）。
	if _, err := s.db.Exec(`INSERT IGNORE INTO user_credentials (uid, app_id, email, password_hash, role, must_change_password, created_at, updated_at)
		SELECT uid, app_id, email, password_hash, role, must_change_password, created_at, updated_at
		FROM users
		WHERE (email IS NOT NULL AND email <> '') OR password_hash <> '' OR role <> 'user'`); err != nil {
		return fmt.Errorf("migrate user_credentials: %w", err)
	}
	// 3. 回填 groups / messages / files 存量记录的 app_id。
	if _, err := s.db.Exec("UPDATE `groups` SET app_id = SUBSTRING(owner_uid, 5) WHERE app_id = '' AND owner_uid LIKE 'sys:%'"); err != nil {
		return fmt.Errorf("backfill sys groups.app_id: %w", err)
	}
	if _, err := s.db.Exec("UPDATE `groups` g LEFT JOIN users u ON g.owner_uid = u.uid SET g.app_id = COALESCE(NULLIF(u.app_id, ''), 'app_goim_official') WHERE g.app_id = ''"); err != nil {
		return fmt.Errorf("backfill groups.app_id: %w", err)
	}
	if _, err := s.db.Exec("UPDATE files f LEFT JOIN users u ON f.owner_uid = u.uid SET f.app_id = COALESCE(NULLIF(u.app_id, ''), 'app_goim_official') WHERE f.app_id = ''"); err != nil {
		return fmt.Errorf("backfill files.app_id: %w", err)
	}
	if _, err := s.db.Exec("UPDATE messages m LEFT JOIN users u ON m.from_uid = u.uid SET m.app_id = COALESCE(NULLIF(u.app_id, ''), 'app_goim_official') WHERE m.app_id = ''"); err != nil {
		return fmt.Errorf("backfill messages.app_id: %w", err)
	}
	return nil
}

const (
	errDupFieldName = 1060
	errDupKeyName   = 1061
	errDupEntry     = 1062
	errBadField     = 1054
	errCantDropKey  = 1091
	errNoSuchTable  = 1146
)

func isMySQLError(err error, codes ...uint16) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) {
		return false
	}
	for _, c := range codes {
		if me.Number == c {
			return true
		}
	}
	return false
}

// isDupKey 判断是否为指定唯一键上的重复（MySQL 8 的键名带表名前缀，如 users.uk_email）。
func isDupKey(err error, key string) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == errDupEntry && strings.Contains(me.Message, key)
}

// ---------- UserStore 实现 ----------

const userSelectFrom = "SELECT u.uid, u.nickname, COALESCE(c.email, ''), u.avatar_file_id, u.signature, COALESCE(c.password_hash, ''), COALESCE(c.role, 'user'), u.is_disabled, COALESCE(c.must_change_password, 0), u.created_at, u.updated_at, COALESCE(u.external_id, ''), u.app_id, u.token_version FROM users u LEFT JOIN user_credentials c ON u.uid = c.uid"

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanUser(row rowScanner) (*User, error) {
	u := &User{}
	err := row.Scan(&u.UID, &u.Nickname, &u.Email, &u.AvatarFileID, &u.Signature, &u.PasswordHash, &u.Role, &u.IsDisabled,
		&u.MustChangePassword, &u.CreatedAt, &u.UpdatedAt, &u.ExternalID, &u.AppID, &u.TokenVersion)
	return u, err
}

// nullableString 把空串存为 NULL（可空唯一列）。
func nullableString(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}

// nullableEmail 把空邮箱存为 NULL，避免唯一索引冲突。
func nullableEmail(email string) interface{} {
	if email == "" {
		return nil
	}
	return strings.ToLower(email)
}

// Create 插入一个新用户：基础 IM 资料写 users，有邮箱/密码/管理员角色时同步写 user_credentials。
func (s *MySQLStore) Create(ctx context.Context, u *User) error {
	role := u.Role
	if role == "" {
		role = "user"
	}
	appID := normalizeAppID(strings.TrimSpace(u.AppID))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create user: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		"INSERT INTO users (uid, app_id, nickname, created_at, updated_at, external_id) VALUES (?, ?, ?, ?, ?, ?)",
		u.UID, appID, u.Nickname, u.CreatedAt, u.UpdatedAt, nullableString(u.ExternalID),
	)
	if isDupKey(err, "uk_app_external_id") || isDupKey(err, "uk_external_id") {
		return ErrExternalIDTaken
	}
	if err != nil {
		return fmt.Errorf("insert user: %w", err)
	}

	needCred := u.Email != "" || u.PasswordHash != "" || role != "user" || u.MustChangePassword
	if needCred {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO user_credentials (uid, app_id, email, password_hash, role, must_change_password, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			u.UID, appID, nullableEmail(u.Email), u.PasswordHash, role, u.MustChangePassword, u.CreatedAt, u.UpdatedAt,
		)
		if isDupKey(err, "uk_cred_app_email") || isDupKey(err, "uk_email") {
			return ErrEmailTaken
		}
		if err != nil {
			return fmt.Errorf("insert user credentials: %w", err)
		}
	}
	u.AppID = appID
	return tx.Commit()
}

// CreateWithAutoUID 从 uid_seq 取号作为 UID；号码已被早期自定义 UID 占用时取下一个。
func (s *MySQLStore) CreateWithAutoUID(ctx context.Context, u *User) error {
	for attempt := 0; attempt < 20; attempt++ {
		res, err := s.db.ExecContext(ctx, "INSERT INTO uid_seq () VALUES ()")
		if err != nil {
			return fmt.Errorf("allocate uid: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("allocate uid: %w", err)
		}
		candidate := *u
		candidate.UID = strconv.FormatInt(id, 10)
		err = s.Create(ctx, &candidate)
		if err == nil {
			u.UID = candidate.UID
			return nil
		}
		if !isDupKey(err, "PRIMARY") {
			return err
		}
	}
	return errors.New("allocate uid: too many collisions")
}

// UpdatePassword 更新用户的密码哈希，并清除「须改密码」标记。
// 如果 UID 不存在则返回错误。
func (s *MySQLStore) UpdatePassword(ctx context.Context, uid, newPasswordHash string) error {
	var appID string
	if err := s.db.QueryRowContext(ctx, "SELECT app_id FROM users WHERE uid = ?", uid).Scan(&appID); err == sql.ErrNoRows {
		return fmt.Errorf("user %s not found", uid)
	} else if err != nil {
		return fmt.Errorf("lookup user for password: %w", err)
	}
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_credentials (uid, app_id, password_hash, must_change_password, created_at, updated_at)
		 VALUES (?, ?, ?, 0, ?, ?)
		 ON DUPLICATE KEY UPDATE password_hash = VALUES(password_hash), must_change_password = 0, updated_at = VALUES(updated_at)`,
		uid, normalizeAppID(appID), newPasswordHash, now, now,
	)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	return nil
}

// GetByUID 按 UID 获取用户。未找到时返回 nil。
func (s *MySQLStore) GetByUID(ctx context.Context, uid string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, userSelectFrom+" WHERE u.uid = ?", uid))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select user: %w", err)
	}
	return u, nil
}

// GetByEmail 按邮箱获取默认应用下的用户。未找到时返回 nil。
func (s *MySQLStore) GetByEmail(ctx context.Context, email string) (*User, error) {
	return s.GetByEmailInApp(ctx, DefaultAppID, email)
}

// GetByEmailInApp 按 (appID, email) 获取指定应用下的本地账号。未找到时返回 nil。
func (s *MySQLStore) GetByEmailInApp(ctx context.Context, appID, email string) (*User, error) {
	if email == "" {
		return nil, nil
	}
	u, err := scanUser(s.db.QueryRowContext(ctx, userSelectFrom+" WHERE c.app_id = ? AND c.email = ?", normalizeAppID(appID), strings.ToLower(email)))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select user by email: %w", err)
	}
	return u, nil
}

// GetUsers 批量获取用户。
func (s *MySQLStore) GetUsers(ctx context.Context, uids []string) ([]*User, error) {
	if len(uids) == 0 {
		return []*User{}, nil
	}
	args := make([]interface{}, len(uids))
	for i, uid := range uids {
		args[i] = uid
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uids)), ",")
	rows, err := s.db.QueryContext(ctx, userSelectFrom+" WHERE u.uid IN ("+placeholders+")", args...)
	if err != nil {
		return nil, fmt.Errorf("select users: %w", err)
	}
	return collectUsers(rows)
}

func collectUsers(rows *sql.Rows) ([]*User, error) {
	defer rows.Close()
	users := make([]*User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// UpdateProfile 修改昵称、个性签名和/或头像并刷新 updated_at。
func (s *MySQLStore) UpdateProfile(ctx context.Context, uid string, nickname, signature *string, avatarFileID *int64) error {
	sets := []string{"updated_at = ?"}
	args := []interface{}{time.Now().UnixMilli()}
	if nickname != nil {
		sets = append(sets, "nickname = ?")
		args = append(args, *nickname)
	}
	if signature != nil {
		sets = append(sets, "signature = ?")
		args = append(args, *signature)
	}
	if avatarFileID != nil {
		sets = append(sets, "avatar_file_id = ?")
		args = append(args, *avatarFileID)
	}
	args = append(args, uid)
	res, err := s.db.ExecContext(ctx, "UPDATE users SET "+strings.Join(sets, ", ")+" WHERE uid = ?", args...)
	if err != nil {
		return fmt.Errorf("update profile: %w", err)
	}
	return s.requireAffected(ctx, res, uid)
}

// SetEmail 绑定或更换邮箱（写入 user_credentials，按 (app_id, email) 联合唯一）。
func (s *MySQLStore) SetEmail(ctx context.Context, uid, email string) error {
	var appID string
	if err := s.db.QueryRowContext(ctx, "SELECT app_id FROM users WHERE uid = ?", uid).Scan(&appID); err == sql.ErrNoRows {
		return ErrUserNotFound
	} else if err != nil {
		return fmt.Errorf("lookup user for email: %w", err)
	}
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_credentials (uid, app_id, email, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE email = VALUES(email), updated_at = VALUES(updated_at)`,
		uid, normalizeAppID(appID), nullableEmail(email), now, now,
	)
	if isDupKey(err, "uk_cred_app_email") || isDupKey(err, "uk_email") {
		return ErrEmailTaken
	}
	if err != nil {
		return fmt.Errorf("set email: %w", err)
	}
	_, _ = s.db.ExecContext(ctx, "UPDATE users SET updated_at = ? WHERE uid = ?", now, uid)
	return nil
}

// requireAffected 在 UPDATE 未命中任何行时区分「用户不存在」与「值未变化」。
func (s *MySQLStore) requireAffected(ctx context.Context, res sql.Result, uid string) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	exists, err := s.userExists(ctx, uid)
	if err != nil {
		return err
	}
	if !exists {
		return ErrUserNotFound
	}
	return nil
}

// SearchUsers 搜索未禁用的用户：UID、邮箱精确匹配排在前面，其余为昵称包含匹配。
func (s *MySQLStore) SearchUsers(ctx context.Context, query string, limit int) ([]*User, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []*User{}, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	email := strings.ToLower(query)
	like := "%" + escapeLike(query) + "%"
	rows, err := s.db.QueryContext(ctx,
		userSelectFrom+`
		 WHERE u.is_disabled = 0 AND (u.uid = ? OR c.email = ? OR u.nickname LIKE ?)
		 ORDER BY (u.uid = ?) DESC, (c.email = ?) DESC, u.created_at ASC
		 LIMIT ?`,
		query, email, like, query, email, limit)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	return collectUsers(rows)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ---------- MessageStore 实现 ----------

// Save 将一条聊天消息持久化到消息历史记录。
func (s *MySQLStore) Save(ctx context.Context, msg *proto.Message) error {
	needAck := 0
	if msg.NeedAck {
		needAck = 1
	}
	appID := s.resolveUserAppID(ctx, msg.From)
	_, err := s.db.ExecContext(ctx,
		`INSERT IGNORE INTO messages (msg_id, app_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		msg.MsgId, appID, msg.Seq, msg.Cmd, msg.From, msg.To,
		msg.ChatType, msg.MsgType, msg.Content, msg.Timestamp, needAck,
	)
	if err != nil {
		return fmt.Errorf("insert message: %w", err)
	}
	return nil
}

// saveBatchMaxRows 限制单条 INSERT 的行数。
// 每行 10 个占位符；MySQL 预处理语句上限 65535，故 500 行 = 5000 占位符留足余量。
// 压测积压回放时若整批上万行，会触发 Error 1390 并在 consumer 侧越积越大直至 OOM。
const saveBatchMaxRows = 500

// SaveBatch 使用多值 INSERT 持久化一批消息（超长自动分片）。
// msg_id 主键配合 INSERT IGNORE 提供幂等性，适用于重试与 Kafka 重放。
func (s *MySQLStore) SaveBatch(ctx context.Context, messages []*proto.Message) error {
	if len(messages) == 0 {
		return nil
	}
	for start := 0; start < len(messages); {
		end := start + saveBatchMaxRows
		if end > len(messages) {
			end = len(messages)
		}
		if err := s.saveBatchChunk(ctx, messages[start:end]); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (s *MySQLStore) saveBatchChunk(ctx context.Context, messages []*proto.Message) error {
	const row = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)"
	var query strings.Builder
	query.Grow(180 + len(messages)*len(row))
	query.WriteString(`INSERT IGNORE INTO messages
		(msg_id, app_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled)
		VALUES `)

	args := make([]any, 0, len(messages)*11)
	rows := 0
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		if rows > 0 {
			query.WriteByte(',')
		}
		query.WriteString(row)
		needAck := 0
		if msg.NeedAck {
			needAck = 1
		}
		appID := s.resolveUserAppID(ctx, msg.From)
		args = append(args,
			msg.MsgId, appID, msg.Seq, msg.Cmd, msg.From, msg.To,
			msg.ChatType, msg.MsgType, msg.Content, msg.Timestamp, needAck,
		)
		rows++
	}
	if rows == 0 {
		return nil
	}

	if _, err := s.db.ExecContext(ctx, query.String(), args...); err != nil {
		return fmt.Errorf("insert message batch (%d rows): %w", rows, err)
	}
	return nil
}

// RecallMessage 通过设置内容与 recalled 标记将消息标记为已撤回。
// 只有原始发送者可以撤回自己的消息，且只能在撤回时间窗口内
// （自消息发送起 recallWindowMs 毫秒）。如果没有匹配的行则返回错误。
func (s *MySQLStore) RecallMessage(ctx context.Context, msgID int64, fromUID string, recallWindowMs int64) error {
	cutoff := time.Now().UnixMilli() - recallWindowMs
	result, err := s.db.ExecContext(ctx,
		`UPDATE messages SET content = '{"recalled":true}', recalled = 1 WHERE msg_id = ? AND from_uid = ? AND timestamp >= ?`,
		msgID, fromUID, cutoff,
	)
	if err != nil {
		return fmt.Errorf("recall message: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("message %d not found or not owned by %s", msgID, fromUID)
	}
	return nil
}

// UpdateMessageContent 更新已存储消息的内容。
// 只有作者（fromUID）可以编辑自己的消息。
func (s *MySQLStore) UpdateMessageContent(ctx context.Context, msgID int64, fromUID, newContent string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE messages SET content = ? WHERE msg_id = ? AND from_uid = ?`,
		newContent, msgID, fromUID,
	)
	if err != nil {
		return fmt.Errorf("update message content: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("message %d not found", msgID)
	}
	return nil
}

// QueryHistory 返回两个用户之间的消息，按时间从新到旧排序。
// before 是毫秒级 Unix 时间戳；只返回早于该时间戳的消息。
// limit 限制结果数量（最大 200）。
func (s *MySQLStore) QueryHistory(ctx context.Context, uid1, uid2 string, before int64, limit int) ([]*proto.Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT msg_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled
		 FROM messages
		 WHERE ((from_uid = ? AND to_uid = ?) OR (from_uid = ? AND to_uid = ?))
		   AND timestamp < ?
		 ORDER BY timestamp DESC
		 LIMIT ?`,
		uid1, uid2, uid2, uid1, before, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query history: %w", err)
	}
	defer rows.Close()

	msgs := make([]*proto.Message, 0)
	for rows.Next() {
		m := &proto.Message{}
		var needAck, recalled int
		if err := rows.Scan(
			&m.MsgId, &m.Seq, &m.Cmd, &m.From, &m.To,
			&m.ChatType, &m.MsgType, &m.Content, &m.Timestamp, &needAck, &recalled,
		); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		m.NeedAck = needAck == 1
		if recalled == 1 {
			m.Content = `{"recalled":true}`
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iterate: %w", err)
	}
	return msgs, nil
}

// QueryGroupHistory 返回发送到群组的消息，按时间从新到旧排序。
// before 是毫秒级 Unix 时间戳；只返回早于该时间戳的消息。
// limit 限制结果数量（最大 200）。
func (s *MySQLStore) QueryGroupHistory(ctx context.Context, groupID string, before int64, limit int) ([]*proto.Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT msg_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled
		 FROM messages
		 WHERE to_uid = ? AND chat_type = 2 AND timestamp < ?
		 ORDER BY timestamp DESC
		 LIMIT ?`,
		groupID, before, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query group history: %w", err)
	}
	defer rows.Close()

	msgs := make([]*proto.Message, 0)
	for rows.Next() {
		m := &proto.Message{}
		var needAck, recalled int
		if err := rows.Scan(
			&m.MsgId, &m.Seq, &m.Cmd, &m.From, &m.To,
			&m.ChatType, &m.MsgType, &m.Content, &m.Timestamp, &needAck, &recalled,
		); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		m.NeedAck = needAck == 1
		if recalled == 1 {
			m.Content = `{"recalled":true}`
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iterate: %w", err)
	}
	return msgs, nil
}

// SearchMessages 对消息内容执行全文搜索。
// 访问控制：只返回 uid 作为参与者（from 或 to）的消息。
func (s *MySQLStore) SearchMessages(ctx context.Context, params *SearchParams) (*SearchResult, error) {
	if params == nil {
		return &SearchResult{}, nil
	}

	limit := params.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	// 校验并清理查询 —— 空查询或纯空白查询返回空结果。
	queryText := strings.TrimSpace(params.Query)
	if queryText == "" {
		return &SearchResult{}, nil
	}
	// 转义 BOOLEAN MODE 特殊字符以防止查询注入。
	queryText = escapeBooleanMode(queryText)

	// 根据可选过滤条件动态构建 WHERE 子句。
	query := `SELECT msg_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled
		FROM messages
		WHERE MATCH(content) AGAINST(? IN BOOLEAN MODE)`

	args := []interface{}{queryText}

	// 访问控制：用户必须是 from_uid 或 to_uid。
	if params.Peer != "" {
		// 限定到特定会话。
		query += ` AND ((from_uid = ? AND to_uid = ?) OR (from_uid = ? AND to_uid = ?))`
		args = append(args, params.UID, params.Peer, params.Peer, params.UID)
	} else {
		// 用户参与的所有会话。
		query += ` AND (from_uid = ? OR to_uid = ?)`
		args = append(args, params.UID, params.UID)
	}

	if params.ChatType > 0 {
		query += ` AND chat_type = ?`
		args = append(args, params.ChatType)
	}
	if params.MsgType > 0 {
		query += ` AND msg_type = ?`
		args = append(args, params.MsgType)
	}
	if params.Before > 0 {
		query += ` AND timestamp < ?`
		args = append(args, params.Before)
	}
	if params.After > 0 {
		query += ` AND timestamp > ?`
		args = append(args, params.After)
	}
	if params.Cursor > 0 {
		query += ` AND msg_id < ?`
		args = append(args, params.Cursor)
	}

	query += ` ORDER BY timestamp DESC LIMIT ?`
	args = append(args, limit+1) // 多取一条以检测是否还有更多页

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	msgs := make([]*proto.Message, 0)
	for rows.Next() {
		m := &proto.Message{}
		var needAck, recalled int
		if err := rows.Scan(
			&m.MsgId, &m.Seq, &m.Cmd, &m.From, &m.To,
			&m.ChatType, &m.MsgType, &m.Content, &m.Timestamp, &needAck, &recalled,
		); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		m.NeedAck = needAck == 1
		if recalled == 1 {
			m.Content = `{"recalled":true}`
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iterate: %w", err)
	}

	hasMore := len(msgs) > limit
	if hasMore {
		msgs = msgs[:limit]
	}

	nextCursor := int64(0)
	if hasMore && len(msgs) > 0 {
		nextCursor = msgs[len(msgs)-1].MsgId
	}

	return &SearchResult{
		Messages:   msgs,
		Count:      len(msgs),
		NextCursor: nextCursor,
	}, nil
}

// escapeBooleanMode 转义 MySQL BOOLEAN MODE 特殊字符
// 以防止查询注入。字符：+ - > < ( ) ~ * " @
func escapeBooleanMode(s string) string {
	replacer := strings.NewReplacer(
		"+", `\+`,
		"-", `\-`,
		">", `\>`,
		"<", `\<`,
		"(", `\(`,
		")", `\)`,
		"~", `\~`,
		"*", `\*`,
		`"`, `\"`,
		"@", `\@`,
	)
	return replacer.Replace(s)
}

// ---------- FriendStore 实现 ----------

// SendRequest 发送一条从 fromUID 到 toUID 的好友请求。
// 双方已是好友或任一方向已有待处理请求时返回错误；被拒绝的旧记录（任一方向）会被清除后重新发起。
func (s *MySQLStore) SendRequest(ctx context.Context, fromUID, toUID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin friend request: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT uid, status FROM friends
		 WHERE (uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)
		 FOR UPDATE`,
		fromUID, toUID, toUID, fromUID,
	)
	if err != nil {
		return fmt.Errorf("query friendship: %w", err)
	}
	for rows.Next() {
		var uid string
		var raw int32
		if err := rows.Scan(&uid, &raw); err != nil {
			rows.Close()
			return fmt.Errorf("scan friendship: %w", err)
		}
		status := FriendStatus(raw)
		switch {
		case status == FriendStatusAccepted:
			rows.Close()
			return fmt.Errorf("%s and %s are already friends", fromUID, toUID)
		case status == FriendStatusPending && uid == fromUID:
			rows.Close()
			return fmt.Errorf("friend request already pending from %s to %s", fromUID, toUID)
		case status == FriendStatusPending:
			rows.Close()
			return fmt.Errorf("%s has already sent a friend request to %s", toUID, fromUID)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read friendship: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM friends WHERE ((uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)) AND status = ?`,
		fromUID, toUID, toUID, fromUID, FriendStatusRejected,
	); err != nil {
		return fmt.Errorf("clear rejected request: %w", err)
	}

	now := timeNow()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO friends (uid, friend_uid, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		fromUID, toUID, FriendStatusPending, now, now,
	); err != nil {
		if strings.Contains(err.Error(), "Error 1062") || strings.Contains(err.Error(), "Duplicate entry") {
			return fmt.Errorf("friend request already exists between %s and %s", fromUID, toUID)
		}
		return fmt.Errorf("insert friend request: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO friend_requests (from_uid, to_uid, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		fromUID, toUID, FriendStatusPending, now, now,
	); err != nil {
		return fmt.Errorf("record friend request: %w", err)
	}
	return tx.Commit()
}

// AcceptRequest 接受一条待处理的好友请求。
func (s *MySQLStore) AcceptRequest(ctx context.Context, uid, fromUID string) error {
	return s.resolveRequest(ctx, uid, fromUID, FriendStatusAccepted)
}

// RejectRequest 拒绝一条待处理的好友请求。
func (s *MySQLStore) RejectRequest(ctx context.Context, uid, fromUID string) error {
	return s.resolveRequest(ctx, uid, fromUID, FriendStatusRejected)
}

// resolveRequest 把 fromUID → uid 的待处理请求改为 status，并同步最近一条请求记录。
func (s *MySQLStore) resolveRequest(ctx context.Context, uid, fromUID string, status FriendStatus) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin friend response: %w", err)
	}
	defer tx.Rollback()

	now := timeNow()
	result, err := tx.ExecContext(ctx,
		`UPDATE friends SET status = ?, updated_at = ? WHERE uid = ? AND friend_uid = ? AND status = ?`,
		status, now, fromUID, uid, FriendStatusPending,
	)
	if err != nil {
		return fmt.Errorf("respond friend request: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("no pending friend request from %s to %s", fromUID, uid)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE friend_requests SET status = ?, updated_at = ?
		 WHERE from_uid = ? AND to_uid = ? AND status = ? ORDER BY id DESC LIMIT 1`,
		status, now, fromUID, uid, FriendStatusPending,
	); err != nil {
		return fmt.Errorf("record friend response: %w", err)
	}
	return tx.Commit()
}

// RemoveFriend 移除一条好友关系（任意方向）。
func (s *MySQLStore) RemoveFriend(ctx context.Context, uid, friendUID string) error {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM friends WHERE ((uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)) AND status = ?`,
		uid, friendUID, friendUID, uid, FriendStatusAccepted,
	)
	if err != nil {
		return fmt.Errorf("remove friend: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("friendship not found between %s and %s", uid, friendUID)
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM friend_remarks WHERE (uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)`,
		uid, friendUID, friendUID, uid,
	); err != nil {
		log.Printf("[mysql] clear remarks %s/%s: %v", uid, friendUID, err)
	}
	return nil
}

// SetRemark 设置 uid 给好友 friendUID 的备注，空串清除；双方不是好友时返回 ErrNotFriends。
func (s *MySQLStore) SetRemark(ctx context.Context, uid, friendUID, remark string) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM friends WHERE ((uid = ? AND friend_uid = ?) OR (uid = ? AND friend_uid = ?)) AND status = ?`,
		uid, friendUID, friendUID, uid, FriendStatusAccepted,
	).Scan(&n); err != nil {
		return fmt.Errorf("check friendship: %w", err)
	}
	if n == 0 {
		return ErrNotFriends
	}
	if remark == "" {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM friend_remarks WHERE uid = ? AND friend_uid = ?`, uid, friendUID); err != nil {
			return fmt.Errorf("clear remark: %w", err)
		}
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO friend_remarks (uid, friend_uid, remark, updated_at) VALUES (?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE remark = VALUES(remark), updated_at = VALUES(updated_at)`,
		uid, friendUID, remark, timeNow(),
	); err != nil {
		return fmt.Errorf("set remark: %w", err)
	}
	return nil
}

// GetFriends 返回一个用户的所有已接受好友。
func (s *MySQLStore) GetFriends(ctx context.Context, uid string) ([]*Friend, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT f.uid, f.friend_uid, f.status, f.created_at,
		        COALESCE(u.nickname, IF(f.uid = ?, f.friend_uid, f.uid)), COALESCE(u.avatar_file_id, 0),
		        COALESCE(u.signature, ''), COALESCE(r.remark, '')
		 FROM friends f
		 LEFT JOIN users u ON u.uid = IF(f.uid = ?, f.friend_uid, f.uid)
		 LEFT JOIN friend_remarks r ON r.uid = ? AND r.friend_uid = IF(f.uid = ?, f.friend_uid, f.uid)
		 WHERE (f.uid = ? OR f.friend_uid = ?) AND f.status = ?
		 ORDER BY f.created_at DESC`,
		uid, uid, uid, uid, uid, uid, FriendStatusAccepted,
	)
	if err != nil {
		return nil, fmt.Errorf("get friends: %w", err)
	}
	defer rows.Close()

	friends := make([]*Friend, 0)
	for rows.Next() {
		f := &Friend{}
		var status int32
		if err := rows.Scan(&f.UID, &f.FriendUID, &status, &f.CreatedAt, &f.Nickname, &f.AvatarFileID, &f.Signature, &f.Remark); err != nil {
			return nil, fmt.Errorf("scan friend: %w", err)
		}
		f.Status = FriendStatus(status)
		// 规范化：确保好友始终是"对方"用户。
		if f.UID == uid {
			f.UID, f.FriendUID = f.FriendUID, f.UID
		}
		friends = append(friends, f)
	}
	return friends, rows.Err()
}

// GetPendingRequests 返回一个用户收到的所有待处理好友请求。
func (s *MySQLStore) GetPendingRequests(ctx context.Context, uid string) ([]*FriendRequest, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT f.uid, f.created_at, COALESCE(u.nickname, f.uid), COALESCE(u.avatar_file_id, 0)
		 FROM friends f
		 LEFT JOIN users u ON f.uid = u.uid
		 WHERE f.friend_uid = ? AND f.status = ?
		 ORDER BY f.created_at DESC`,
		uid, FriendStatusPending,
	)
	if err != nil {
		return nil, fmt.Errorf("get pending requests: %w", err)
	}
	defer rows.Close()

	requests := make([]*FriendRequest, 0)
	for rows.Next() {
		req := &FriendRequest{}
		if err := rows.Scan(&req.FromUID, &req.CreatedAt, &req.Nickname, &req.AvatarFileID); err != nil {
			return nil, fmt.Errorf("scan request: %w", err)
		}
		requests = append(requests, req)
	}
	return requests, rows.Err()
}

// GetRequestHistory 返回 uid 发出和收到的好友请求记录（新到旧），每个方向的同一对用户只取最近一条。
func (s *MySQLStore) GetRequestHistory(ctx context.Context, uid string, limit int) ([]*FriendRequestRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.from_uid, r.to_uid, r.status, r.created_at, r.updated_at,
		        COALESCE(u.nickname, IF(r.from_uid = ?, r.to_uid, r.from_uid)), COALESCE(u.avatar_file_id, 0)
		 FROM friend_requests r
		 JOIN (SELECT MAX(id) AS id FROM friend_requests WHERE from_uid = ? OR to_uid = ? GROUP BY from_uid, to_uid) latest
		   ON latest.id = r.id
		 LEFT JOIN users u ON u.uid = IF(r.from_uid = ?, r.to_uid, r.from_uid)
		 ORDER BY r.created_at DESC, r.id DESC
		 LIMIT ?`,
		uid, uid, uid, uid, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("get request history: %w", err)
	}
	defer rows.Close()

	records := make([]*FriendRequestRecord, 0)
	for rows.Next() {
		rec := &FriendRequestRecord{}
		var status int32
		if err := rows.Scan(&rec.FromUID, &rec.ToUID, &status, &rec.CreatedAt, &rec.UpdatedAt, &rec.Nickname, &rec.AvatarFileID); err != nil {
			return nil, fmt.Errorf("scan request record: %w", err)
		}
		rec.Status = FriendStatus(status)
		records = append(records, rec)
	}
	return records, rows.Err()
}

// ---------- 管理员 UserStore 方法 ----------

// ListUsers 返回按创建时间排序的用户分页列表。
func (s *MySQLStore) ListUsers(ctx context.Context, offset, limit int) ([]*User, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count users: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		userSelectFrom+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?",
		limit, offset,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list users: %w", err)
	}
	users, err := collectUsers(rows)
	return users, total, err
}

// DeleteUser 删除用户及其社交关系（好友、好友请求、备注、群成员、未读计数、屏蔽），在一个事务里完成。
// 消息、文件与举报保留（对方的聊天记录与审计）。如果用户不存在则返回错误。
func (s *MySQLStore) DeleteUser(ctx context.Context, uid string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, "DELETE FROM users WHERE uid = ?", uid)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("user %s not found", uid)
	}
	cleanup := []struct {
		query string
		args  int
	}{
		{"DELETE FROM user_credentials WHERE uid = ?", 1},
		{"DELETE FROM user_push_tokens WHERE uid = ?", 1},
		{"DELETE FROM friends WHERE uid = ? OR friend_uid = ?", 2},
		{"DELETE FROM friend_requests WHERE from_uid = ? OR to_uid = ?", 2},
		{"DELETE FROM friend_remarks WHERE uid = ? OR friend_uid = ?", 2},
		{"DELETE FROM group_members WHERE uid = ?", 1},
		{"DELETE FROM unread WHERE uid = ?", 1},
		{"DELETE FROM user_blocks WHERE owner_uid = ? OR target_uid = ?", 2},
	}
	for _, c := range cleanup {
		args := []interface{}{uid}
		if c.args == 2 {
			args = append(args, uid)
		}
		// user_blocks 由 moderation 包建表，可能不存在。
		if _, err := tx.ExecContext(ctx, c.query, args...); err != nil && !isMySQLError(err, errNoSuchTable) {
			return fmt.Errorf("delete user: %s: %w", c.query, err)
		}
	}
	return tx.Commit()
}

// userExists 检查用户是否存在。
// 供 UpdateUserRole / UpdateUserDisabled 使用:MySQL 默认语义下
// UPDATE 值不变时 RowsAffected=0,需借此区分"用户不存在"与"幂等更新成功"。
func (s *MySQLStore) userExists(ctx context.Context, uid string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE uid = ?", uid).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// UpdateUserRole 更新用户的角色（存储在 user_credentials）。如果用户不存在则返回错误。
func (s *MySQLStore) UpdateUserRole(ctx context.Context, uid, role string) error {
	var appID string
	if err := s.db.QueryRowContext(ctx, "SELECT app_id FROM users WHERE uid = ?", uid).Scan(&appID); err == sql.ErrNoRows {
		return fmt.Errorf("user %s not found", uid)
	} else if err != nil {
		return fmt.Errorf("check user %s: %w", uid, err)
	}
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_credentials (uid, app_id, role, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE role = VALUES(role), updated_at = VALUES(updated_at)`,
		uid, normalizeAppID(appID), role, now, now,
	)
	if err != nil {
		return fmt.Errorf("update user role: %w", err)
	}
	return nil
}

// UpdateUserDisabled 更新用户的禁用状态。如果用户不存在则返回错误。
// 与 UpdateUserRole 相同,附加 AND is_disabled <> ? 排除幂等更新误报。
func (s *MySQLStore) UpdateUserDisabled(ctx context.Context, uid string, disabled bool) error {
	val := 0
	if disabled {
		val = 1
	}
	result, err := s.db.ExecContext(ctx, "UPDATE users SET is_disabled = ? WHERE uid = ? AND is_disabled <> ?", val, uid, val)
	if err != nil {
		return fmt.Errorf("update user disabled: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		ok, err := s.userExists(ctx, uid)
		if err != nil {
			return fmt.Errorf("check user %s: %w", uid, err)
		}
		if !ok {
			return fmt.Errorf("user %s not found", uid)
		}
	}
	return nil
}

// CountUsers 返回已注册用户的总数。
func (s *MySQLStore) CountUsers(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return count, nil
}

// ---------- 管理员 MessageStore 方法 ----------

// BrowseMessages 全局返回最近的消息（仅管理员，无访问控制）。
func (s *MySQLStore) BrowseMessages(ctx context.Context, before int64, limit int) ([]*proto.Message, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if before <= 0 {
		before = time.Now().UnixMilli()
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT msg_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled
		 FROM messages WHERE timestamp < ? ORDER BY timestamp DESC LIMIT ?`,
		before, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("browse messages: %w", err)
	}
	defer rows.Close()

	msgs := make([]*proto.Message, 0)
	for rows.Next() {
		m := &proto.Message{}
		var needAck, recalled int
		if err := rows.Scan(
			&m.MsgId, &m.Seq, &m.Cmd, &m.From, &m.To,
			&m.ChatType, &m.MsgType, &m.Content, &m.Timestamp, &needAck, &recalled,
		); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		m.NeedAck = needAck == 1
		if recalled == 1 {
			m.Content = `{"recalled":true}`
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

// UserConversations 实现 AdminConversationStore：每个会话取最后一条消息，并带上消息数与对方昵称 / 群名。
func (s *MySQLStore) UserConversations(ctx context.Context, uid string, limit int) ([]*ConversationSummary, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	const cols = "msg_id, seq, cmd, from_uid, to_uid, chat_type, msg_type, content, timestamp, need_ack, recalled"
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.peer, t.chat_type, t.cnt, COALESCE(u.nickname, g.name, ''),
		       t.msg_id, t.seq, t.cmd, t.from_uid, t.to_uid, t.msg_type, t.content, t.timestamp, t.need_ack, t.recalled
		FROM (
			SELECT c.*,
			       ROW_NUMBER() OVER (PARTITION BY c.chat_type, c.peer ORDER BY c.timestamp DESC, c.msg_id DESC) AS rn,
			       COUNT(*) OVER (PARTITION BY c.chat_type, c.peer) AS cnt
			FROM (
				SELECT `+cols+`, CASE WHEN from_uid = ? THEN to_uid ELSE from_uid END AS peer
				FROM messages WHERE chat_type = 1 AND (from_uid = ? OR to_uid = ?)
				UNION ALL
				SELECT `+cols+`, to_uid AS peer
				FROM messages WHERE chat_type = 2
				  AND (from_uid = ? OR to_uid IN (SELECT group_id FROM group_members WHERE uid = ?))
			) c
		) t
		LEFT JOIN users u ON t.chat_type = 1 AND u.uid = t.peer
		LEFT JOIN `+"`groups`"+` g ON t.chat_type = 2 AND g.id = t.peer
		WHERE t.rn = 1
		ORDER BY t.timestamp DESC
		LIMIT ?`,
		uid, uid, uid, uid, uid, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("user conversations: %w", err)
	}
	defer rows.Close()

	out := make([]*ConversationSummary, 0)
	for rows.Next() {
		c := &ConversationSummary{}
		m := &proto.Message{}
		var needAck, recalled int
		if err := rows.Scan(
			&c.Peer, &c.ChatType, &c.MessageCount, &c.Title,
			&m.MsgId, &m.Seq, &m.Cmd, &m.From, &m.To, &m.MsgType, &m.Content, &m.Timestamp, &needAck, &recalled,
		); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		m.ChatType = c.ChatType
		m.NeedAck = needAck == 1
		if recalled == 1 {
			m.Content = `{"recalled":true}`
		}
		c.LastMessage = m
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteMessage 按 ID 删除一条消息（仅管理员）。
func (s *MySQLStore) DeleteMessage(ctx context.Context, msgID int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM messages WHERE msg_id = ?", msgID)
	if err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("message %d not found", msgID)
	}
	return nil
}

// CountMessages 返回已存储消息的总数。
func (s *MySQLStore) CountMessages(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages").Scan(&count); err != nil {
		return 0, fmt.Errorf("count messages: %w", err)
	}
	return count, nil
}

// timeNow 返回当前毫秒级 Unix 时间戳。为可测试性而提取。
func timeNow() int64 {
	return time.Now().UnixMilli()
}
