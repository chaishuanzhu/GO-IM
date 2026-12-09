package console

import (
	"context"
	"errors"
	stdhtml "html"
	"log"
	"strings"

	"github.com/im/internal/appauth"
)

// BootstrapOptions 控制首次启动自动初始化超管与默认官方应用。
type BootstrapOptions struct {
	SuperAdminEmail string                                                          // 为空时默认使用 admin@goim.local
	DefaultAppID    string                                                          // 为空时默认使用 app_goim_official
	DevMode         bool                                                            // 开发模式允许固定初始密码便于本地联调
	SendEmail       func(ctx context.Context, to, subject, text, html string) error // 可选：向新创建的超管发送初始密码邮件
}

// Bootstrap 确保平台至少存在一位超级管理员和一个默认官方应用。
// 若新建了超管账号，返回其初始明文密码（生产环境通过邮件或启动日志交付，首次登录须改密）。
func (a *API) Bootstrap(ctx context.Context, opt BootstrapOptions) (initialPassword string, err error) {
	explicitEmail := strings.ToLower(strings.TrimSpace(opt.SuperAdminEmail))
	email := explicitEmail
	if email == "" {
		email = "admin@goim.local"
	}

	var admin *appauth.ConsoleUser
	if explicitEmail == "" {
		users, err := a.store.ListConsoleUsers(ctx)
		if err != nil {
			return "", err
		}
		for _, u := range users {
			if u.Role == appauth.RoleSuperAdmin {
				admin = u
				break
			}
		}
	}

	if admin == nil {
		if existing, err := a.store.GetConsoleUserByEmail(ctx, email); err == nil {
			existing.Role = appauth.RoleSuperAdmin
			existing.Status = 1
			if existing.MaxApps < 50 {
				existing.MaxApps = 50
			}
			if err := a.store.UpdateConsoleUser(ctx, existing); err != nil {
				return "", err
			}
			admin = existing
		} else if errors.Is(err, appauth.ErrNotFound) {
			pw := generateInitialPassword()
			mustChange := true
			if opt.DevMode && explicitEmail == "" {
				pw = "admin123456"
				mustChange = false
			}
			hash, err := hashPassword(pw)
			if err != nil {
				return "", err
			}
			u := &appauth.ConsoleUser{
				Email:              email,
				Nickname:           "平台超管",
				PasswordHash:       hash,
				Role:               appauth.RoleSuperAdmin,
				Status:             1,
				MaxApps:            50,
				MustChangePassword: mustChange,
				TokenVersion:       1,
			}
			if err := a.store.CreateConsoleUser(ctx, u); err != nil {
				return "", err
			}
			admin = u
			initialPassword = pw
			if opt.SendEmail != nil {
				subject, text, htmlBody := consoleSuperAdminMail(email, pw)
				if mErr := opt.SendEmail(ctx, email, subject, text, htmlBody); mErr != nil {
					log.Printf("[console] WARNING: send super_admin email to %s failed: %v; initial_password=%s", email, mErr, pw)
				} else {
					log.Printf("[console] bootstrapped super_admin email=%s (initial password emailed, must_change=%v)", email, mustChange)
				}
			} else {
				log.Printf("[console] bootstrapped super_admin email=%s initial_password=%s (must_change=%v)", email, pw, mustChange)
			}
		} else {
			return "", err
		}
	}

	defaultAppID := strings.TrimSpace(opt.DefaultAppID)
	if defaultAppID == "" {
		defaultAppID = "app_goim_official"
	}
	if _, err := a.store.GetApp(ctx, defaultAppID); errors.Is(err, appauth.ErrNotFound) {
		_ = a.store.CreateApp(ctx, &appauth.App{
			AppID:               defaultAppID,
			OwnerID:             admin.ID,
			Name:                "GO-IM 官方客户端",
			Description:         "第一方全平台即时通讯默认应用",
			Status:              1,
			AllowClientRegister: true,
			MultiDevice:         "per_platform",
		})
		// 为默认官方应用预置官方 KMP 客户端包名，防止切 enforce 后自锁
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "ios",
			Identifier: "com.goim.kmp",
			Remark:     "GO-IM Official iOS",
			Enabled:    true,
		})
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "ipados",
			Identifier: "com.goim.kmp",
			Remark:     "GO-IM Official iPadOS",
			Enabled:    true,
		})
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "android",
			Identifier: "com.goim.kmp",
			Remark:     "GO-IM Official Android",
			Enabled:    true,
		})
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "macos",
			Identifier: "com.goim.kmp.desktop",
			Remark:     "GO-IM Official macOS",
			Enabled:    true,
		})
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "windows",
			Identifier: "com.goim.kmp.desktop",
			Remark:     "GO-IM Official Windows",
			Enabled:    true,
		})
		_ = a.store.AddClientIdentity(ctx, &appauth.ClientIdentity{
			AppID:      defaultAppID,
			Platform:   "linux",
			Identifier: "com.goim.kmp.desktop",
			Remark:     "GO-IM Official Linux",
			Enabled:    true,
		})
		a.engine.NotifyReload(ctx, defaultAppID)
	}
	return initialPassword, nil
}

func consoleSuperAdminMail(email, password string) (subject, text, htmlBody string) {
	subject = "GO-IM Console 超级管理员账号已创建"
	text = "GO-IM 管理后台已为你创建超级管理员账号。\n\n" +
		"登录邮箱：" + email + "\n" +
		"初始密码：" + password + "\n\n" +
		"首次登录管理后台（/console/）后需要先设置新密码。请妥善保管本邮件，改密后可删除。\n"
	htmlBody = `<div style="font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;max-width:480px;margin:0 auto;padding:24px;color:#1f2329">` +
		`<h2 style="margin:0 0 16px;font-size:18px">GO-IM Console</h2>` +
		`<p style="margin:0 0 12px">已为你创建管理后台超级管理员账号。</p>` +
		`<p style="margin:0 0 4px">登录邮箱：` + stdhtml.EscapeString(email) + `</p>` +
		`<p style="margin:0 0 4px">初始密码：</p>` +
		`<p style="margin:0 0 16px;font-size:22px;font-weight:600;font-family:Menlo,Consolas,monospace;letter-spacing:2px">` + stdhtml.EscapeString(password) + `</p>` +
		`<p style="margin:0;color:#8f959e;font-size:13px">首次登录管理后台（/console/）后需要先设置新密码。请妥善保管本邮件，改密后可删除。</p>` +
		`</div>`
	return
}
