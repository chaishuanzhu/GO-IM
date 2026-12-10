package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/im/internal/appauth"
	"github.com/im/internal/repo"
)

// ImUserService 抽象应用内 IM 终端用户管控能力（可选，无 MySQL 时使用内存兜底）。
type ImUserService interface {
	ListAppUsers(ctx context.Context, appID, query string, limit, offset int) ([]ImUserView, int, error)
	ImportAppUser(ctx context.Context, appID, externalID, nickname string) (*ImUserView, error)
	SetAppUserDisabled(ctx context.Context, appID, uid string, disabled bool) error
	RevokeAppUserToken(ctx context.Context, appID, uid string) (int64, error)
	CountOnlineUsers(ctx context.Context) int
}

// ImUserView 是返回给管理后台的 IM 终端用户视图。
type ImUserView struct {
	UID          string `json:"uid"`
	AppID        string `json:"app_id"`
	ExternalID   string `json:"external_id"`
	Nickname     string `json:"nickname"`
	Online       bool   `json:"online"`
	Disabled     bool   `json:"disabled"`
	TokenVersion int64  `json:"token_version"`
	CreatedAt    int64  `json:"created_at"`
}

// Deps 汇总 Console API 依赖。
type Deps struct {
	Engine    *appauth.Engine
	JWTSecret string
	ImUsers   ImUserService // 可为 nil（自动回退到内置内存演示/测试存储）
}

// API 处理所有 /console/v1/* 请求。
type API struct {
	engine    *appauth.Engine
	store     appauth.Store
	jwtSecret []byte
	imUsers   ImUserService
}

// New 创建 Console API 实例。
func New(d Deps) *API {
	secret := d.JWTSecret
	if secret == "" {
		secret = "goim-console-default-secret"
	}
	users := d.ImUsers
	if users == nil {
		users = newMemoryImUserService()
	}
	return &API{
		engine:    d.Engine,
		store:     d.Engine.Store(),
		jwtSecret: []byte(secret),
		imUsers:   users,
	}
}

// ServeHTTP 实现 http.Handler，统一分发 /console/v1/*。
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 允许开发期跨域联调
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, Prefix)
	path = strings.Trim(path, "/")

	// 公开路由：登录
	if path == "auth/login" && r.Method == http.MethodPost {
		a.handleLogin(w, r)
		return
	}

	// 以下路由均需后台 JWT 鉴权
	actor, code, err := a.authenticate(r)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}

	// 允许改密与读取自身信息；其余接口在 must_change_password=true 时强制拦回
	switch {
	case path == "auth/me" && r.Method == http.MethodGet:
		a.handleMe(w, r, actor)
		return
	case path == "auth/change-password" && r.Method == http.MethodPost:
		a.handleChangePassword(w, r, actor)
		return
	}
	if actor.MustChangePassword {
		writeErr(w, http.StatusForbidden, "must_change_password")
		return
	}

	// 平台级路由
	switch {
	case path == "overview" && r.Method == http.MethodGet:
		if actor.Role != appauth.RoleSuperAdmin {
			writeErr(w, http.StatusForbidden, "super_admin required")
			return
		}
		a.handleOverview(w, r)
		return
	case path == "developers" && r.Method == http.MethodGet:
		if actor.Role != appauth.RoleSuperAdmin {
			writeErr(w, http.StatusForbidden, "super_admin required")
			return
		}
		a.handleListDevelopers(w, r)
		return
	case path == "developers" && r.Method == http.MethodPost:
		if actor.Role != appauth.RoleSuperAdmin {
			writeErr(w, http.StatusForbidden, "super_admin required")
			return
		}
		a.handleCreateDeveloper(w, r, actor)
		return
	case strings.HasPrefix(path, "developers/") && r.Method == http.MethodPatch:
		if actor.Role != appauth.RoleSuperAdmin {
			writeErr(w, http.StatusForbidden, "super_admin required")
			return
		}
		idStr := strings.TrimPrefix(path, "developers/")
		a.handleUpdateDeveloper(w, r, actor, idStr)
		return
	case path == "audit-logs" && r.Method == http.MethodGet:
		if actor.Role != appauth.RoleSuperAdmin {
			writeErr(w, http.StatusForbidden, "super_admin required")
			return
		}
		a.handleListAuditLogs(w, r)
		return
	case path == "apps" && r.Method == http.MethodGet:
		a.handleListApps(w, r, actor)
		return
	case path == "apps" && r.Method == http.MethodPost:
		a.handleCreateApp(w, r, actor)
		return
	}

	// 应用级路由：apps/{app_id}[/...]
	if strings.HasPrefix(path, "apps/") {
		a.routeAppScoped(w, r, actor, strings.TrimPrefix(path, "apps/"))
		return
	}

	writeErr(w, http.StatusNotFound, "not found")
}

func (a *API) routeAppScoped(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, rest string) {
	parts := strings.Split(rest, "/")
	appID := parts[0]
	app, code, err := a.authorizeApp(r.Context(), actor, appID)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}

	switch len(parts) {
	case 1:
		switch r.Method {
		case http.MethodGet:
			a.handleGetApp(w, r, app)
		case http.MethodPatch:
			a.handleUpdateApp(w, r, actor, app)
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case 2:
		switch parts[1] {
		case "clients":
			if r.Method == http.MethodGet {
				a.handleListClients(w, r, app)
			} else if r.Method == http.MethodPost {
				a.handleAddClient(w, r, actor, app)
			} else {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		case "keys":
			if r.Method == http.MethodGet {
				a.handleListKeys(w, r, app)
			} else if r.Method == http.MethodPost {
				a.handleCreateKey(w, r, actor, app)
			} else {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		case "users":
			if r.Method == http.MethodGet {
				a.handleListImUsers(w, r, app)
			} else if r.Method == http.MethodPost {
				a.handleImportImUser(w, r, actor, app)
			} else {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		default:
			writeErr(w, http.StatusNotFound, "not found")
		}
	case 3:
		switch parts[1] {
		case "clients":
			if parts[2] == "simulate" && r.Method == http.MethodPost {
				a.handleSimulateClient(w, r, app)
				return
			}
			if r.Method == http.MethodPatch {
				a.handleToggleClient(w, r, actor, app, parts[2])
			} else if r.Method == http.MethodDelete {
				a.handleDeleteClient(w, r, actor, app, parts[2])
			} else {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		case "keys":
			if r.Method == http.MethodPatch {
				a.handleToggleKey(w, r, actor, app, parts[2])
			} else if r.Method == http.MethodDelete {
				a.handleDeleteKey(w, r, actor, app, parts[2])
			} else {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		default:
			writeErr(w, http.StatusNotFound, "not found")
		}
	case 4:
		if parts[1] == "users" && r.Method == http.MethodPost {
			uid := parts[2]
			switch parts[3] {
			case "disable":
				a.handleDisableImUser(w, r, actor, app, uid)
				return
			case "revoke-token":
				a.handleRevokeImUserToken(w, r, actor, app, uid)
				return
			}
		}
		writeErr(w, http.StatusNotFound, "not found")
	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}

// --- Auth Handlers ---

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	u, err := a.store.GetConsoleUserByEmail(r.Context(), req.Email)
	if err != nil || !checkPasswordHash(u.PasswordHash, req.Password) {
		writeErr(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if u.Status != 1 {
		writeErr(w, http.StatusForbidden, "account disabled")
		return
	}
	tok, err := a.signToken(u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "sign token failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok,
		"user":  u,
	})
}

func (a *API) handleMe(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser) {
	used, _ := a.store.CountAppsByOwner(r.Context(), actor.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"user":          actor,
		"used_apps":     used,
		"app_auth_mode": a.engine.Mode(),
	})
}

func (a *API) handleChangePassword(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser) {
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(req.NewPassword) < 6 || len(req.NewPassword) > 72 {
		writeErr(w, http.StatusBadRequest, "password length must be 6-72")
		return
	}
	if !checkPasswordHash(actor.PasswordHash, req.OldPassword) {
		writeErr(w, http.StatusUnauthorized, "old password incorrect")
		return
	}
	hash, err := hashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "hash failed")
		return
	}
	if err := a.store.UpdateConsolePassword(r.Context(), actor.ID, hash, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- Platform Super Admin Handlers ---

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devs, _ := a.store.ListConsoleUsers(ctx)
	apps, _ := a.store.ListApps(ctx, 0)
	audits, totalAudits, _ := a.store.ListAuditLogs(ctx, appauth.AuditFilter{Limit: 100})

	activeApps := 0
	for _, ap := range apps {
		if ap.Status == 1 {
			activeApps++
		}
	}
	activeDevs := 0
	for _, d := range devs {
		if d.Status == 1 {
			activeDevs++
		}
	}
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	rejected24h := 0
	for _, l := range audits {
		if l.Category == "auth_reject" && l.CreatedAt >= cutoff {
			rejected24h++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total_developers":  len(devs),
		"active_developers": activeDevs,
		"total_apps":        len(apps),
		"active_apps":       activeApps,
		"online_im_users":   a.imUsers.CountOnlineUsers(ctx),
		"rejected_24h":      rejected24h,
		"total_audit_logs":  totalAudits,
		"app_auth_mode":     a.engine.Mode(),
	})
}

func (a *API) handleListDevelopers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devs, err := a.store.ListConsoleUsers(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type devItem struct {
		*appauth.ConsoleUser
		UsedApps int `json:"used_apps"`
	}
	out := make([]devItem, 0, len(devs))
	for _, d := range devs {
		n, _ := a.store.CountAppsByOwner(ctx, d.ID)
		out = append(out, devItem{ConsoleUser: d, UsedApps: n})
	}
	writeJSON(w, http.StatusOK, map[string]any{"developers": out})
}

func (a *API) handleCreateDeveloper(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser) {
	var req struct {
		Email    string `json:"email"`
		Nickname string `json:"nickname"`
		MaxApps  int    `json:"max_apps"`
		Password string `json:"password"` // 可选，留空自动生成随机密码
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || !strings.Contains(email, "@") {
		writeErr(w, http.StatusBadRequest, "valid email required")
		return
	}
	maxApps := req.MaxApps
	if maxApps <= 0 {
		maxApps = 5
	}
	pw := strings.TrimSpace(req.Password)
	mustChange := false
	if pw == "" {
		pw = generateInitialPassword()
		mustChange = true
	}
	hash, err := hashPassword(pw)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "hash failed")
		return
	}
	nick := strings.TrimSpace(req.Nickname)
	if nick == "" {
		nick = strings.Split(email, "@")[0]
	}
	u := &appauth.ConsoleUser{
		Email:              email,
		Nickname:           nick,
		PasswordHash:       hash,
		Role:               appauth.RoleDeveloper,
		Status:             1,
		MaxApps:            maxApps,
		MustChangePassword: mustChange,
		TokenVersion:       1,
	}
	if err := a.store.CreateConsoleUser(r.Context(), u); err != nil {
		if errors.Is(err, appauth.ErrAlreadyExists) {
			writeErr(w, http.StatusConflict, "email already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.audit(r.Context(), "app_admin", actor.Email, "developer.created", "", u.Email, "ok", "max_apps="+strconv.Itoa(maxApps))
	writeJSON(w, http.StatusCreated, map[string]any{
		"developer":        u,
		"initial_password": pw,
	})
}

func (a *API) handleUpdateDeveloper(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid developer id")
		return
	}
	u, err := a.store.GetConsoleUserByID(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "developer not found")
		return
	}
	if u.Role == appauth.RoleSuperAdmin {
		writeErr(w, http.StatusForbidden, "cannot modify super_admin")
		return
	}
	var req struct {
		Nickname *string `json:"nickname"`
		Status   *int    `json:"status"`
		MaxApps  *int    `json:"max_apps"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.Nickname != nil {
		u.Nickname = strings.TrimSpace(*req.Nickname)
	}
	if req.MaxApps != nil && *req.MaxApps > 0 {
		u.MaxApps = *req.MaxApps
	}
	if req.Status != nil {
		if *req.Status == 0 {
			u.Status = 0
			u.TokenVersion++
		} else {
			u.Status = 1
		}
	}
	if err := a.store.UpdateConsoleUser(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.audit(r.Context(), "app_admin", actor.Email, "developer.updated", "", u.Email, "ok", "status="+strconv.Itoa(u.Status))
	writeJSON(w, http.StatusOK, map[string]any{"developer": u})
}

func (a *API) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	logs, total, err := a.store.ListAuditLogs(r.Context(), appauth.AuditFilter{
		Category: r.URL.Query().Get("category"),
		AppID:    r.URL.Query().Get("app_id"),
		Limit:    limit,
		Offset:   offset,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs, "total": total})
}

// --- App Handlers ---

func (a *API) handleListApps(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser) {
	ctx := r.Context()
	ownerFilter := int64(0)
	if actor.Role != appauth.RoleSuperAdmin {
		ownerFilter = actor.ID
	}
	apps, err := a.store.ListApps(ctx, ownerFilter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type appSummary struct {
		*appauth.App
		EnabledClients int `json:"enabled_clients"`
		EnabledKeys    int `json:"enabled_keys"`
	}
	out := make([]appSummary, 0, len(apps))
	for _, ap := range apps {
		clients, _ := a.store.ListClientIdentities(ctx, ap.AppID)
		keys, _ := a.store.ListAPIKeys(ctx, ap.AppID)
		ec, ek := 0, 0
		for _, c := range clients {
			if c.Enabled {
				ec++
			}
		}
		for _, k := range keys {
			if k.Enabled {
				ek++
			}
		}
		out = append(out, appSummary{App: ap, EnabledClients: ec, EnabledKeys: ek})
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out})
}

func (a *API) handleCreateApp(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser) {
	var req struct {
		Name                string `json:"name"`
		Description         string `json:"description"`
		AllowClientRegister bool   `json:"allow_client_register"`
		MultiDevice         string `json:"multi_device"`
		WebhookURL          string `json:"webhook_url"`
		WebhookSecret       string `json:"webhook_secret"`
		WebhookEvents       string `json:"webhook_events"`
		BeforeSendURL       string `json:"before_send_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "app name required")
		return
	}
	if actor.Role != appauth.RoleSuperAdmin {
		used, err := a.store.CountAppsByOwner(r.Context(), actor.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if used >= actor.MaxApps {
			writeErr(w, http.StatusForbidden, appauth.ErrQuotaExceeded.Error())
			return
		}
	}
	md := req.MultiDevice
	if md != "single" && md != "per_platform" && md != "unlimited" {
		md = "per_platform"
	}
	ap := &appauth.App{
		AppID:               appauth.GenerateAppID(name),
		OwnerID:             actor.ID,
		Name:                name,
		Description:         strings.TrimSpace(req.Description),
		Status:              1,
		AllowClientRegister: req.AllowClientRegister,
		MultiDevice:         md,
		WebhookURL:          strings.TrimSpace(req.WebhookURL),
		WebhookSecret:       strings.TrimSpace(req.WebhookSecret),
		WebhookEvents:       strings.TrimSpace(req.WebhookEvents),
		BeforeSendURL:       strings.TrimSpace(req.BeforeSendURL),
	}
	if msg := validateWebhookConfig(ap); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if err := a.store.CreateApp(r.Context(), ap); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), ap.AppID)
	a.audit(r.Context(), "app_admin", actor.Email, "app.created", ap.AppID, ap.AppID, "ok", "name="+ap.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"app": ap})
}

func (a *API) handleGetApp(w http.ResponseWriter, r *http.Request, app *appauth.App) {
	ctx := r.Context()
	clients, _ := a.store.ListClientIdentities(ctx, app.AppID)
	keys, _ := a.store.ListAPIKeys(ctx, app.AppID)
	_, totalUsers, _ := a.imUsers.ListAppUsers(ctx, app.AppID, "", 1, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"app":          app,
		"client_count": len(clients),
		"key_count":    len(keys),
		"user_count":   totalUsers,
	})
}

func (a *API) handleUpdateApp(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App) {
	var req struct {
		Name                *string `json:"name"`
		Description         *string `json:"description"`
		Status              *int    `json:"status"`
		AllowClientRegister *bool   `json:"allow_client_register"`
		MultiDevice         *string `json:"multi_device"`
		WebhookURL          *string `json:"webhook_url"`
		WebhookSecret       *string `json:"webhook_secret"` // 只写：留空或不传则保持原密钥
		WebhookEvents       *string `json:"webhook_events"`
		BeforeSendURL       *string `json:"before_send_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	wasActive := app.Status == 1
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		app.Name = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		app.Description = strings.TrimSpace(*req.Description)
	}
	if req.Status != nil {
		if *req.Status == 0 {
			app.Status = 0
		} else {
			app.Status = 1
		}
	}
	if req.AllowClientRegister != nil {
		app.AllowClientRegister = *req.AllowClientRegister
	}
	if req.MultiDevice != nil && (*req.MultiDevice == "single" || *req.MultiDevice == "per_platform" || *req.MultiDevice == "unlimited") {
		app.MultiDevice = *req.MultiDevice
	}
	if req.WebhookURL != nil {
		app.WebhookURL = strings.TrimSpace(*req.WebhookURL)
	}
	if req.WebhookEvents != nil {
		app.WebhookEvents = strings.TrimSpace(*req.WebhookEvents)
	}
	if req.BeforeSendURL != nil {
		app.BeforeSendURL = strings.TrimSpace(*req.BeforeSendURL)
	}
	if req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		app.WebhookSecret = strings.TrimSpace(*req.WebhookSecret)
	}
	if msg := validateWebhookConfig(app); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}

	if err := a.store.UpdateApp(r.Context(), app); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	if wasActive && app.Status == 0 {
		a.engine.NotifyKickApp(r.Context(), app.AppID)
		a.audit(r.Context(), "app_admin", actor.Email, "app.disabled", app.AppID, app.AppID, "ok", "broadcast kick_app")
	} else {
		a.audit(r.Context(), "app_admin", actor.Email, "app.updated", app.AppID, app.AppID, "ok", "status="+strconv.Itoa(app.Status))
	}
	writeJSON(w, http.StatusOK, map[string]any{"app": app})
}

// --- Client Whitelist Handlers ---

func (a *API) handleListClients(w http.ResponseWriter, r *http.Request, app *appauth.App) {
	list, err := a.store.ListClientIdentities(r.Context(), app.AppID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": list})
}

func (a *API) handleAddClient(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App) {
	var req struct {
		Platform   string `json:"platform"`
		Identifier string `json:"identifier"`
		Remark     string `json:"remark"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	plat := strings.ToLower(strings.TrimSpace(req.Platform))
	ident := strings.TrimSpace(req.Identifier)
	if !appauth.ValidPlatform(plat) || ident == "" {
		writeErr(w, http.StatusBadRequest, "valid platform and identifier required")
		return
	}
	ci := &appauth.ClientIdentity{
		AppID:      app.AppID,
		Platform:   plat,
		Identifier: ident,
		Remark:     strings.TrimSpace(req.Remark),
		Enabled:    true,
	}
	if err := a.store.AddClientIdentity(r.Context(), ci); err != nil {
		if errors.Is(err, appauth.ErrAlreadyExists) {
			writeErr(w, http.StatusConflict, "client identity already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "app_admin", actor.Email, "client_identity.added", app.AppID, ident, "ok", plat+":"+ident)
	writeJSON(w, http.StatusCreated, map[string]any{"client": ci})
}

func (a *API) handleToggleClient(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := a.store.SetClientIdentityEnabled(r.Context(), app.AppID, id, req.Enabled); err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "app_admin", actor.Email, "client_identity.toggled", app.AppID, idStr, "ok", "enabled="+strconv.FormatBool(req.Enabled))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleDeleteClient(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := a.store.DeleteClientIdentity(r.Context(), app.AppID, id); err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "app_admin", actor.Email, "client_identity.deleted", app.AppID, idStr, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleSimulateClient(w http.ResponseWriter, r *http.Request, app *appauth.App) {
	var req struct {
		Platform   string `json:"platform"`
		Identifier string `json:"identifier"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	_, err := a.engine.VerifyClientStrict(app.AppID, req.Platform, req.Identifier)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"allowed": false,
			"code":    err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"allowed": true,
		"code":    "ok",
	})
}

// --- API Key Handlers ---

func (a *API) handleListKeys(w http.ResponseWriter, r *http.Request, app *appauth.App) {
	list, err := a.store.ListAPIKeys(r.Context(), app.AppID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": list})
}

func (a *API) handleCreateKey(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App) {
	var req struct {
		Name      string `json:"name"`
		Scopes    string `json:"scopes"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	scopes := strings.TrimSpace(req.Scopes)
	if scopes == "" {
		scopes = "users,groups,messages,signals,reports"
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "服务端凭证"
	}
	keyID, secret := appauth.GenerateAPIKeyPair()
	k := &appauth.APIKey{
		KeyID:      keyID,
		AppID:      app.AppID,
		Name:       name,
		AuthMode:   appauth.AuthModeHMAC,
		SecretHash: appauth.HashSecret(secret),
		Secret:     secret,
		Scopes:     scopes,
		Enabled:    true,
		ExpiresAt:  req.ExpiresAt,
	}
	if err := a.store.CreateAPIKey(r.Context(), k); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "key_change", actor.Email, "apikey.created", app.AppID, keyID, "ok", "scopes="+scopes)
	// Secret 仅在创建响应中一次性返回
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":    k,
		"secret": secret,
	})
}

func (a *API) handleToggleKey(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, keyID string) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := a.store.SetAPIKeyEnabled(r.Context(), app.AppID, keyID, req.Enabled); err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "key not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "key_change", actor.Email, "apikey.toggled", app.AppID, keyID, "ok", "enabled="+strconv.FormatBool(req.Enabled))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleDeleteKey(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, keyID string) {
	if err := a.store.DeleteAPIKey(r.Context(), app.AppID, keyID); err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "key not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.engine.NotifyReload(r.Context(), app.AppID)
	a.audit(r.Context(), "key_change", actor.Email, "apikey.deleted", app.AppID, keyID, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- App-scoped IM Users Handlers ---

func (a *API) handleListImUsers(w http.ResponseWriter, r *http.Request, app *appauth.App) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	users, total, err := a.imUsers.ListAppUsers(r.Context(), app.AppID, q, limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users, "total": total})
}

func (a *API) handleImportImUser(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App) {
	var req struct {
		ExternalID string `json:"external_id"`
		Nickname   string `json:"nickname"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	ext := strings.TrimSpace(req.ExternalID)
	if ext == "" {
		writeErr(w, http.StatusBadRequest, "external_id required")
		return
	}
	u, err := a.imUsers.ImportAppUser(r.Context(), app.AppID, ext, strings.TrimSpace(req.Nickname))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.audit(r.Context(), "user_admin", actor.Email, "im_user.imported", app.AppID, u.UID, "ok", "ext="+ext)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (a *API) handleDisableImUser(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, uid string) {
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := a.imUsers.SetAppUserDisabled(r.Context(), app.AppID, uid, req.Disabled); err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found in this app")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	act := "im_user.enabled"
	if req.Disabled {
		act = "im_user.disabled"
	}
	a.audit(r.Context(), "user_admin", actor.Email, act, app.AppID, uid, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleRevokeImUserToken(w http.ResponseWriter, r *http.Request, actor *appauth.ConsoleUser, app *appauth.App, uid string) {
	ver, err := a.imUsers.RevokeAppUserToken(r.Context(), app.AppID, uid)
	if err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found in this app")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.audit(r.Context(), "user_admin", actor.Email, "im_user.token_revoked", app.AppID, uid, "ok", "ver="+strconv.FormatInt(ver, 10))
	writeJSON(w, http.StatusOK, map[string]any{"token_version": ver})
}

// --- Helpers ---

func (a *API) audit(ctx context.Context, cat, actor, action, appID, target, result, detail string) {
	_ = a.store.AppendAuditLog(ctx, &appauth.AuditLog{
		Category: cat,
		Actor:    actor,
		Action:   action,
		AppID:    appID,
		Target:   target,
		Result:   result,
		Detail:   detail,
	})
}

// validateWebhookConfig 校验回调配置：地址必须是 http(s) URL；配置了 webhook_url 或 before_send_url 时必须有签名密钥
// （接入方靠它验证回调来自网关）。返回空串表示通过。
func validateWebhookConfig(app *appauth.App) string {
	for _, u := range []string{app.WebhookURL, app.BeforeSendURL} {
		if u == "" {
			continue
		}
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return "webhook_url / before_send_url must be an http(s) URL"
		}
	}
	if (app.WebhookURL != "" || app.BeforeSendURL != "") && app.WebhookSecret == "" {
		return "webhook_secret is required when webhook_url or before_send_url is set"
	}
	return ""
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// ---------------------------------------------------------------------------
// Gateway / Repo adapter + in-memory fallback for ImUserService
// ---------------------------------------------------------------------------

// GatewayUserAdapter 把现有的 repo.ExternalUserStore + gateway.Server 账号控制适配为 ImUserService。
type GatewayUserAdapter struct {
	Users         repo.ExternalUserStore
	DB            *sql.DB
	DefaultAppID  string
	IsOnline      func(ctx context.Context, uid string) bool
	OnlineCount   func(ctx context.Context) int
	SetDisabled   func(ctx context.Context, uid string, disabled bool) error
	RevokeTokens  func(ctx context.Context, uid string) (int64, error)
	ListUsersByFn func(ctx context.Context, appID, q string, limit, offset int) ([]ImUserView, int, error)
}

func (g *GatewayUserAdapter) ListAppUsers(ctx context.Context, appID, query string, limit, offset int) ([]ImUserView, int, error) {
	if g.ListUsersByFn != nil {
		users, total, err := g.ListUsersByFn(ctx, appID, query, limit, offset)
		if err != nil {
			return nil, 0, err
		}
		if g.IsOnline != nil {
			for i := range users {
				users[i].Online = g.IsOnline(ctx, users[i].UID)
			}
		}
		return users, total, nil
	}
	if g.DB == nil {
		return []ImUserView{}, 0, nil
	}
	return g.listFromDB(ctx, appID, query, limit, offset)
}

func (g *GatewayUserAdapter) listFromDB(ctx context.Context, appID, query string, limit, offset int) ([]ImUserView, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var conds []string
	var args []any
	conds = append(conds, "u.app_id = ?")
	args = append(args, appID)
	if q := strings.TrimSpace(query); q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(u.uid LIKE ? OR u.nickname LIKE ? OR COALESCE(c.email, '') LIKE ? OR COALESCE(u.external_id, '') LIKE ?)")
		args = append(args, like, like, like, like)
	}
	where := " WHERE " + strings.Join(conds, " AND ")

	var total int
	if err := g.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM users u LEFT JOIN user_credentials c ON u.uid = c.uid"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []ImUserView{}, 0, nil
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := g.DB.QueryContext(ctx,
		"SELECT u.uid, u.nickname, COALESCE(c.email, ''), COALESCE(u.external_id, ''), u.is_disabled, u.token_version, u.created_at FROM users u LEFT JOIN user_credentials c ON u.uid = c.uid"+
			where+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?", qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]ImUserView, 0, limit)
	for rows.Next() {
		var u ImUserView
		var email, extID string
		var disabled int
		if err := rows.Scan(&u.UID, &u.Nickname, &email, &extID, &disabled, &u.TokenVersion, &u.CreatedAt); err != nil {
			return nil, 0, err
		}
		u.AppID = appID
		u.Disabled = disabled != 0
		if extID != "" {
			u.ExternalID = extID
		} else if email != "" {
			u.ExternalID = email
		}
		if g.IsOnline != nil {
			u.Online = g.IsOnline(ctx, u.UID)
		}
		out = append(out, u)
	}
	return out, total, rows.Err()
}

func (g *GatewayUserAdapter) ImportAppUser(ctx context.Context, appID, externalID, nickname string) (*ImUserView, error) {
	if g.Users == nil {
		return nil, errors.New("user store unavailable")
	}
	if nickname == "" {
		nickname = externalID
	}
	u, _, err := g.Users.UpsertExternalUser(ctx, appID, externalID, &nickname, nil)
	if err != nil {
		return nil, err
	}
	return &ImUserView{
		UID:          u.UID,
		AppID:        appID,
		ExternalID:   externalID,
		Nickname:     u.Nickname,
		Disabled:     u.IsDisabled,
		TokenVersion: u.TokenVersion,
		CreatedAt:    u.CreatedAt,
	}, nil
}

func (g *GatewayUserAdapter) SetAppUserDisabled(ctx context.Context, _, uid string, disabled bool) error {
	if g.SetDisabled == nil {
		return errors.New("account control unavailable")
	}
	return g.SetDisabled(ctx, uid, disabled)
}

func (g *GatewayUserAdapter) RevokeAppUserToken(ctx context.Context, _, uid string) (int64, error) {
	if g.RevokeTokens == nil {
		return 0, errors.New("account control unavailable")
	}
	return g.RevokeTokens(ctx, uid)
}

func (g *GatewayUserAdapter) CountOnlineUsers(ctx context.Context) int {
	if g.OnlineCount == nil {
		return 0
	}
	return g.OnlineCount(ctx)
}

type memoryImUserService struct {
	users map[string]*ImUserView // uid -> view
	seq   int64
}

func newMemoryImUserService() *memoryImUserService {
	return &memoryImUserService{
		users: make(map[string]*ImUserView),
		seq:   100100,
	}
}

func (m *memoryImUserService) ListAppUsers(_ context.Context, appID, query string, limit, offset int) ([]ImUserView, int, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []ImUserView
	for _, u := range m.users {
		if u.AppID != appID {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(u.UID), q) &&
			!strings.Contains(strings.ToLower(u.ExternalID), q) &&
			!strings.Contains(strings.ToLower(u.Nickname), q) {
			continue
		}
		out = append(out, *u)
	}
	total := len(out)
	if offset >= total {
		return []ImUserView{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return out[offset:end], total, nil
}

func (m *memoryImUserService) ImportAppUser(_ context.Context, appID, externalID, nickname string) (*ImUserView, error) {
	for _, u := range m.users {
		if u.AppID == appID && u.ExternalID == externalID {
			if nickname != "" {
				u.Nickname = nickname
			}
			cp := *u
			return &cp, nil
		}
	}
	m.seq++
	if nickname == "" {
		nickname = externalID
	}
	u := &ImUserView{
		UID:          strconv.FormatInt(m.seq, 10),
		AppID:        appID,
		ExternalID:   externalID,
		Nickname:     nickname,
		TokenVersion: 1,
		CreatedAt:    time.Now().Unix(),
	}
	m.users[u.UID] = u
	cp := *u
	return &cp, nil
}

func (m *memoryImUserService) SetAppUserDisabled(_ context.Context, appID, uid string, disabled bool) error {
	u, ok := m.users[uid]
	if !ok || u.AppID != appID {
		return appauth.ErrNotFound
	}
	u.Disabled = disabled
	if disabled {
		u.Online = false
	}
	return nil
}

func (m *memoryImUserService) RevokeAppUserToken(_ context.Context, appID, uid string) (int64, error) {
	u, ok := m.users[uid]
	if !ok || u.AppID != appID {
		return 0, appauth.ErrNotFound
	}
	u.TokenVersion++
	u.Online = false
	return u.TokenVersion, nil
}

func (m *memoryImUserService) CountOnlineUsers(_ context.Context) int {
	n := 0
	for _, u := range m.users {
		if u.Online && !u.Disabled {
			n++
		}
	}
	return n
}
