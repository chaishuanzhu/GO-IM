package appauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// MySQLStore 是 Store 的 MySQL 实现。
type MySQLStore struct {
	db  *sql.DB
	box *SecretBox
}

var _ Store = (*MySQLStore)(nil)

// NewMySQLStore 执行幂等建表/迁移并返回 MySQLStore。
func NewMySQLStore(db *sql.DB, box *SecretBox) (*MySQLStore, error) {
	if box == nil {
		box = NewSecretBox("")
	}
	s := &MySQLStore{db: db, box: box}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *MySQLStore) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS console_users (
			id                   BIGINT AUTO_INCREMENT PRIMARY KEY,
			email                VARCHAR(191) NOT NULL UNIQUE,
			nickname             VARCHAR(64)  NOT NULL DEFAULT '',
			password_hash        VARCHAR(255) NOT NULL,
			role                 VARCHAR(32)  NOT NULL DEFAULT 'developer',
			status               TINYINT      NOT NULL DEFAULT 1,
			max_apps             INT          NOT NULL DEFAULT 5,
			must_change_password TINYINT      NOT NULL DEFAULT 0,
			token_version        BIGINT       NOT NULL DEFAULT 1,
			created_at           BIGINT       NOT NULL,
			updated_at           BIGINT       NOT NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS apps (
			app_id              VARCHAR(64)  NOT NULL PRIMARY KEY,
			secret_hash         CHAR(64)     NOT NULL DEFAULT '',
			webhook_url         VARCHAR(512) NOT NULL DEFAULT '',
			webhook_secret_hash CHAR(64)     NOT NULL DEFAULT '',
			status              TINYINT      NOT NULL DEFAULT 1,
			created_at          BIGINT       NOT NULL DEFAULT 0,
			updated_at          BIGINT       NOT NULL DEFAULT 0
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS app_client_identities (
			id         BIGINT AUTO_INCREMENT PRIMARY KEY,
			app_id     VARCHAR(64)  NOT NULL,
			platform   VARCHAR(16)  NOT NULL,
			identifier VARCHAR(255) NOT NULL,
			remark     VARCHAR(128) NOT NULL DEFAULT '',
			enabled    TINYINT      NOT NULL DEFAULT 1,
			created_at BIGINT       NOT NULL,
			UNIQUE KEY uk_app_plat_id (app_id, platform, identifier),
			INDEX idx_app_enabled (app_id, enabled)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS app_api_keys (
			key_id       VARCHAR(64)  NOT NULL PRIMARY KEY,
			app_id       VARCHAR(64)  NOT NULL,
			name         VARCHAR(64)  NOT NULL DEFAULT '',
			auth_mode    VARCHAR(16)  NOT NULL DEFAULT 'hmac',
			secret_hash  CHAR(64)     NOT NULL,
			secret_enc   VARBINARY(512) NULL,
			scopes       VARCHAR(255) NOT NULL DEFAULT 'users,groups,messages,signals,reports',
			enabled      TINYINT      NOT NULL DEFAULT 1,
			last_used_at BIGINT       NOT NULL DEFAULT 0,
			expires_at   BIGINT       NOT NULL DEFAULT 0,
			created_at   BIGINT       NOT NULL,
			INDEX idx_keys_app (app_id, enabled)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS console_audit_logs (
			id         BIGINT AUTO_INCREMENT PRIMARY KEY,
			category   VARCHAR(32)  NOT NULL,
			actor      VARCHAR(191) NOT NULL DEFAULT '',
			action     VARCHAR(64)  NOT NULL,
			app_id     VARCHAR(64)  NOT NULL DEFAULT '',
			target     VARCHAR(128) NOT NULL DEFAULT '',
			result     VARCHAR(16)  NOT NULL DEFAULT 'ok',
			detail     VARCHAR(512) NOT NULL DEFAULT '',
			created_at BIGINT       NOT NULL,
			INDEX idx_audit_time (created_at),
			INDEX idx_audit_app_time (app_id, created_at)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
	}

	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("appauth migrate: %w", err)
		}
	}

	// 幂等增量列（兼容旧版 apps 与 users 表；MySQL error 1060 = Duplicate column name）。
	alters := []string{
		`ALTER TABLE apps ADD COLUMN owner_id BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE apps ADD COLUMN name VARCHAR(64) NOT NULL DEFAULT ''`,
		`ALTER TABLE apps ADD COLUMN description VARCHAR(255) NOT NULL DEFAULT ''`,
		`ALTER TABLE apps ADD COLUMN allow_client_register TINYINT NOT NULL DEFAULT 0`,
		`ALTER TABLE apps ADD COLUMN multi_device VARCHAR(24) NOT NULL DEFAULT 'per_platform'`,
		`ALTER TABLE apps ADD COLUMN webhook_secret_enc VARBINARY(512) NULL`,
		`ALTER TABLE apps ADD COLUMN webhook_events VARCHAR(512) NOT NULL DEFAULT ''`,
		`ALTER TABLE apps ADD COLUMN before_send_url VARCHAR(512) NOT NULL DEFAULT ''`,
		`ALTER TABLE apps ADD INDEX idx_apps_owner (owner_id)`,
		`ALTER TABLE users ADD COLUMN app_id VARCHAR(64) NOT NULL DEFAULT 'app_default'`,
		`ALTER TABLE users ADD INDEX idx_users_app_created (app_id, created_at)`,
	}
	for _, q := range alters {
		if _, err := s.db.Exec(q); err != nil && !isDuplicateColumnOrKey(err) {
			// users 表在某些纯 appauth 测试库中可能不存在，忽略 table doesn't exist (1146)。
			if !isTableNotFound(err) {
				return fmt.Errorf("appauth alter: %w", err)
			}
		}
	}
	return nil
}

func isDuplicateColumnOrKey(err error) bool {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1060 || me.Number == 1061
	}
	return false
}

func isDuplicateEntry(err error) bool {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1062
	}
	return false
}

func isTableNotFound(err error) bool {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1146
	}
	return false
}

func boolToTiny(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- Console Users ---

func (s *MySQLStore) CreateConsoleUser(ctx context.Context, u *ConsoleUser) error {
	now := time.Now().Unix()
	email := strings.ToLower(strings.TrimSpace(u.Email))
	if u.CreatedAt == 0 {
		u.CreatedAt = now
	}
	u.UpdatedAt = now
	if u.TokenVersion == 0 {
		u.TokenVersion = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO console_users (email, nickname, password_hash, role, status, max_apps, must_change_password, token_version, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		email, u.Nickname, u.PasswordHash, u.Role, u.Status, u.MaxApps, boolToTiny(u.MustChangePassword), u.TokenVersion, u.CreatedAt, u.UpdatedAt,
	)
	if err != nil {
		if isDuplicateEntry(err) {
			return ErrAlreadyExists
		}
		return err
	}
	id, _ := res.LastInsertId()
	u.ID = id
	u.Email = email
	return nil
}

func scanConsoleUser(row interface{ Scan(dest ...any) error }) (*ConsoleUser, error) {
	var u ConsoleUser
	var mustChange int
	if err := row.Scan(
		&u.ID, &u.Email, &u.Nickname, &u.PasswordHash, &u.Role,
		&u.Status, &u.MaxApps, &mustChange, &u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.MustChangePassword = mustChange != 0
	return &u, nil
}

const consoleUserCols = `id, email, nickname, password_hash, role, status, max_apps, must_change_password, token_version, created_at, updated_at`

func (s *MySQLStore) GetConsoleUserByID(ctx context.Context, id int64) (*ConsoleUser, error) {
	return scanConsoleUser(s.db.QueryRowContext(ctx, `SELECT `+consoleUserCols+` FROM console_users WHERE id = ?`, id))
}

func (s *MySQLStore) GetConsoleUserByEmail(ctx context.Context, email string) (*ConsoleUser, error) {
	return scanConsoleUser(s.db.QueryRowContext(ctx, `SELECT `+consoleUserCols+` FROM console_users WHERE email = ?`, strings.ToLower(strings.TrimSpace(email))))
}

func (s *MySQLStore) ListConsoleUsers(ctx context.Context) ([]*ConsoleUser, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+consoleUserCols+` FROM console_users ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ConsoleUser
	for rows.Next() {
		u, err := scanConsoleUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *MySQLStore) UpdateConsoleUser(ctx context.Context, u *ConsoleUser) error {
	u.UpdatedAt = time.Now().Unix()
	res, err := s.db.ExecContext(ctx,
		`UPDATE console_users SET nickname = ?, role = ?, status = ?, max_apps = ?, token_version = ?, updated_at = ? WHERE id = ?`,
		u.Nickname, u.Role, u.Status, u.MaxApps, u.TokenVersion, u.UpdatedAt, u.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *MySQLStore) UpdateConsolePassword(ctx context.Context, id int64, passwordHash string, clearMustChange bool) error {
	now := time.Now().Unix()
	var (
		res sql.Result
		err error
	)
	if clearMustChange {
		res, err = s.db.ExecContext(ctx,
			`UPDATE console_users SET password_hash = ?, must_change_password = 0, updated_at = ? WHERE id = ?`,
			passwordHash, now, id,
		)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE console_users SET password_hash = ?, updated_at = ? WHERE id = ?`,
			passwordHash, now, id,
		)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Apps ---

func (s *MySQLStore) CreateApp(ctx context.Context, a *App) error {
	now := time.Now().Unix()
	if a.CreatedAt == 0 {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	if a.MultiDevice == "" {
		a.MultiDevice = "per_platform"
	}
	whEnc, err := s.box.Encrypt(a.WebhookSecret)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO apps (app_id, owner_id, name, description, status, allow_client_register, multi_device, webhook_url, webhook_secret_hash, webhook_secret_enc, webhook_events, before_send_url, secret_hash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		a.AppID, a.OwnerID, a.Name, a.Description, a.Status, boolToTiny(a.AllowClientRegister),
		a.MultiDevice, a.WebhookURL, HashSecret(a.WebhookSecret), whEnc, a.WebhookEvents, a.BeforeSendURL,
		a.CreatedAt, a.UpdatedAt,
	)
	if err != nil {
		if isDuplicateEntry(err) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

const appCols = `app_id, owner_id, name, description, status, allow_client_register, multi_device, webhook_url, webhook_secret_enc, webhook_events, before_send_url, created_at, updated_at`

func (s *MySQLStore) scanApp(row interface{ Scan(dest ...any) error }) (*App, error) {
	var a App
	var allowReg int
	var whEnc []byte
	if err := row.Scan(
		&a.AppID, &a.OwnerID, &a.Name, &a.Description, &a.Status,
		&allowReg, &a.MultiDevice, &a.WebhookURL, &whEnc, &a.WebhookEvents, &a.BeforeSendURL,
		&a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.AllowClientRegister = allowReg != 0
	if a.Name == "" {
		a.Name = a.AppID
	}
	if len(whEnc) > 0 {
		if plain, err := s.box.Decrypt(whEnc); err == nil {
			a.WebhookSecret = plain
		}
	}
	return &a, nil
}

func (s *MySQLStore) GetApp(ctx context.Context, appID string) (*App, error) {
	return s.scanApp(s.db.QueryRowContext(ctx, `SELECT `+appCols+` FROM apps WHERE app_id = ?`, appID))
}

func (s *MySQLStore) ListApps(ctx context.Context, ownerID int64) ([]*App, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if ownerID > 0 {
		rows, err = s.db.QueryContext(ctx, `SELECT `+appCols+` FROM apps WHERE owner_id = ? ORDER BY created_at DESC`, ownerID)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+appCols+` FROM apps ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*App
	for rows.Next() {
		a, err := s.scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *MySQLStore) CountAppsByOwner(ctx context.Context, ownerID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps WHERE owner_id = ?`, ownerID).Scan(&n)
	return n, err
}

func (s *MySQLStore) UpdateApp(ctx context.Context, a *App) error {
	a.UpdatedAt = time.Now().Unix()
	if a.WebhookSecret != "" {
		whEnc, err := s.box.Encrypt(a.WebhookSecret)
		if err != nil {
			return err
		}
		_, err = s.db.ExecContext(ctx,
			`UPDATE apps SET name = ?, description = ?, status = ?, allow_client_register = ?, multi_device = ?,
			 webhook_url = ?, webhook_secret_hash = ?, webhook_secret_enc = ?, webhook_events = ?, before_send_url = ?, updated_at = ?
			 WHERE app_id = ?`,
			a.Name, a.Description, a.Status, boolToTiny(a.AllowClientRegister), a.MultiDevice,
			a.WebhookURL, HashSecret(a.WebhookSecret), whEnc, a.WebhookEvents, a.BeforeSendURL, a.UpdatedAt, a.AppID,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE apps SET name = ?, description = ?, status = ?, allow_client_register = ?, multi_device = ?,
		 webhook_url = ?, webhook_events = ?, before_send_url = ?, updated_at = ?
		 WHERE app_id = ?`,
		a.Name, a.Description, a.Status, boolToTiny(a.AllowClientRegister), a.MultiDevice,
		a.WebhookURL, a.WebhookEvents, a.BeforeSendURL, a.UpdatedAt, a.AppID,
	)
	return err
}

// --- Client Identities ---

func (s *MySQLStore) AddClientIdentity(ctx context.Context, ci *ClientIdentity) error {
	if ci.CreatedAt == 0 {
		ci.CreatedAt = time.Now().Unix()
	}
	ci.Platform = strings.ToLower(strings.TrimSpace(ci.Platform))
	ci.Identifier = strings.TrimSpace(ci.Identifier)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO app_client_identities (app_id, platform, identifier, remark, enabled, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		ci.AppID, ci.Platform, ci.Identifier, ci.Remark, boolToTiny(ci.Enabled), ci.CreatedAt,
	)
	if err != nil {
		if isDuplicateEntry(err) {
			return ErrAlreadyExists
		}
		return err
	}
	id, _ := res.LastInsertId()
	ci.ID = id
	return nil
}

func (s *MySQLStore) ListClientIdentities(ctx context.Context, appID string) ([]*ClientIdentity, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if appID != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, app_id, platform, identifier, remark, enabled, created_at FROM app_client_identities WHERE app_id = ? ORDER BY id DESC`, appID)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, app_id, platform, identifier, remark, enabled, created_at FROM app_client_identities ORDER BY id DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ClientIdentity
	for rows.Next() {
		var c ClientIdentity
		var en int
		if err := rows.Scan(&c.ID, &c.AppID, &c.Platform, &c.Identifier, &c.Remark, &en, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Enabled = en != 0
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (s *MySQLStore) SetClientIdentityEnabled(ctx context.Context, appID string, id int64, enabled bool) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE app_client_identities SET enabled = ? WHERE id = ? AND app_id = ?`,
		boolToTiny(enabled), id, appID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *MySQLStore) DeleteClientIdentity(ctx context.Context, appID string, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM app_client_identities WHERE id = ? AND app_id = ?`, id, appID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- API Keys ---

func (s *MySQLStore) CreateAPIKey(ctx context.Context, k *APIKey) error {
	if k.CreatedAt == 0 {
		k.CreatedAt = time.Now().Unix()
	}
	var secEnc []byte
	if k.Secret != "" {
		var err error
		secEnc, err = s.box.Encrypt(k.Secret)
		if err != nil {
			return err
		}
		if k.SecretHash == "" {
			k.SecretHash = HashSecret(k.Secret)
		}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO app_api_keys (key_id, app_id, name, auth_mode, secret_hash, secret_enc, scopes, enabled, last_used_at, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.KeyID, k.AppID, k.Name, k.AuthMode, k.SecretHash, secEnc, k.Scopes, boolToTiny(k.Enabled),
		k.LastUsedAt, k.ExpiresAt, k.CreatedAt,
	)
	if err != nil {
		if isDuplicateEntry(err) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

func (s *MySQLStore) ListAPIKeys(ctx context.Context, appID string) ([]*APIKey, error) {
	var (
		rows *sql.Rows
		err  error
	)
	q := `SELECT key_id, app_id, name, auth_mode, secret_hash, secret_enc, scopes, enabled, last_used_at, expires_at, created_at FROM app_api_keys`
	if appID != "" {
		rows, err = s.db.QueryContext(ctx, q+` WHERE app_id = ? ORDER BY created_at DESC`, appID)
	} else {
		rows, err = s.db.QueryContext(ctx, q+` ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIKey
	for rows.Next() {
		var k APIKey
		var en int
		var enc []byte
		if err := rows.Scan(
			&k.KeyID, &k.AppID, &k.Name, &k.AuthMode, &k.SecretHash, &enc,
			&k.Scopes, &en, &k.LastUsedAt, &k.ExpiresAt, &k.CreatedAt,
		); err != nil {
			return nil, err
		}
		k.Enabled = en != 0
		if len(enc) > 0 {
			if plain, err := s.box.Decrypt(enc); err == nil {
				k.Secret = plain
			}
		}
		out = append(out, &k)
	}
	return out, rows.Err()
}

func (s *MySQLStore) SetAPIKeyEnabled(ctx context.Context, appID, keyID string, enabled bool) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE app_api_keys SET enabled = ? WHERE key_id = ? AND app_id = ?`,
		boolToTiny(enabled), keyID, appID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *MySQLStore) DeleteAPIKey(ctx context.Context, appID, keyID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM app_api_keys WHERE key_id = ? AND app_id = ?`, keyID, appID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *MySQLStore) TouchAPIKeyUsed(ctx context.Context, keyID string, ts int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_api_keys SET last_used_at = ? WHERE key_id = ?`, ts, keyID)
	return err
}

// --- Audit Logs ---

func (s *MySQLStore) AppendAuditLog(ctx context.Context, l *AuditLog) error {
	if l.CreatedAt == 0 {
		l.CreatedAt = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO console_audit_logs (category, actor, action, app_id, target, result, detail, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		l.Category, l.Actor, l.Action, l.AppID, l.Target, l.Result, l.Detail, l.CreatedAt,
	)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	l.ID = id
	return nil
}

func (s *MySQLStore) ListAuditLogs(ctx context.Context, f AuditFilter) ([]*AuditLog, int, error) {
	var conds []string
	var args []any
	if f.Category != "" {
		conds = append(conds, "category = ?")
		args = append(args, f.Category)
	}
	if f.AppID != "" {
		conds = append(conds, "app_id = ?")
		args = append(args, f.AppID)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM console_audit_logs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, category, actor, action, app_id, target, result, detail, created_at FROM console_audit_logs`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		qArgs...,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*AuditLog, 0)
	for rows.Next() {
		var l AuditLog
		if err := rows.Scan(&l.ID, &l.Category, &l.Actor, &l.Action, &l.AppID, &l.Target, &l.Result, &l.Detail, &l.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, &l)
	}
	return out, total, rows.Err()
}
