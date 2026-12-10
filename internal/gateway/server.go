package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/im/api/proto"
	"github.com/im/configs"
	"github.com/im/internal/appauth"
	"github.com/im/internal/moderation"
	"github.com/im/internal/pkg/jwt"
	"github.com/im/internal/pkg/snowflake"
	"github.com/im/internal/push"
	"github.com/im/internal/repo"
	"github.com/panjf2000/gnet/v2"
	"golang.org/x/crypto/bcrypt"
)

// Server 是支持 WebSocket 和/或 gnet TCP 传输的网关服务器。
type Server struct {
	clients    ClientRegistry
	router     *Router
	jwtMgr     *jwt.Manager
	userStore  repo.UserStore    // MySQL 禁用时为 nil
	msgStore   repo.MessageStore // MySQL 禁用时为 nil(管理员 API)
	groupStore GroupStore        // 群聊禁用时为 nil
	authCfg    configs.AuthConfig
	adminUIDs  map[string]bool // 具有管理员权限的 UID(来自配置)
	heartbeat  time.Duration
	heartFail  int
	connCfg    configs.GatewayConnConfig

	snow        *snowflake.Generator // 用于生成文件 ID
	objectStore ObjectStore          // 文件上传禁用时为 nil
	maxUpload   int64                // 最大上传大小(字节)

	// 文件记录与直传(nil = 未启用)。
	fileStore   repo.FileStore
	direct      DirectUploader
	directMax   int64
	uploadTTL   time.Duration
	downloadTTL time.Duration
	thumbSem    chan struct{} // 限制直传图片缩略图的并发生成

	// 邮箱验证码(nil = 未启用注册/找回密码/绑定邮箱)。
	mailer Mailer
	codes  CodeStore

	// 管理后台可改的系统设置(nil = 注册开放、多端策略取启动配置)。
	settings *SettingsManager

	// 在线状态(nil = 只看本网关的连接)。
	presence Presence

	// 屏蔽与举报(nil = /user/block*、/user/report、/admin/reports* 返回 503)。
	moderation *moderation.Service

	// 离线推送 token(nil = /device/push-token 返回 503)。
	pushTokens push.TokenStore

	// 账号状态缓存与跨网关踢下线(nil = 只踢本节点)。
	accounts accountCache
	peers    PeerBroadcaster

	// 多应用双通道准入校验引擎(nil = 关闭校验)。
	appAuth *appauth.Engine

	// WebSocket
	upgrader websocket.Upgrader

	// gnet
	gnetHandler *GnetHandler
}

// NewServer 创建一个网关 Server。
func NewServer(clients ClientRegistry, router *Router, jwtMgr *jwt.Manager,
	userStore repo.UserStore, msgStore repo.MessageStore, groupStore GroupStore,
	authCfg configs.AuthConfig,
	heartbeat time.Duration, heartFail int,
	connCfg configs.GatewayConnConfig, allowedOrigins []string,
	snow *snowflake.Generator, objectStore ObjectStore, maxUpload int64,
	adminUIDs []string) *Server {

	adminSet := make(map[string]bool, len(adminUIDs))
	for _, uid := range adminUIDs {
		adminSet[uid] = true
	}

	s := &Server{
		clients:     clients,
		router:      router,
		jwtMgr:      jwtMgr,
		userStore:   userStore,
		msgStore:    msgStore,
		groupStore:  groupStore,
		authCfg:     authCfg,
		adminUIDs:   adminSet,
		heartbeat:   heartbeat,
		heartFail:   heartFail,
		connCfg:     connCfg,
		snow:        snow,
		objectStore: objectStore,
		maxUpload:   maxUpload,
	}
	s.upgrader = websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     buildOriginChecker(allowedOrigins),
	}
	return s
}

// buildOriginChecker 返回一个 Origin 检查函数。
// 允许列表为空表示允许所有来源(开发模式)。
func buildOriginChecker(allowed []string) func(r *http.Request) bool {
	if len(allowed) == 0 {
		return func(r *http.Request) bool { return true }
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, origin := range allowed {
		allowedSet[origin] = true
	}
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true // 同源请求没有 Origin 头
		}
		return allowedSet[origin]
	}
}

// Recovery 用 panic 恢复包装一个 http.Handler。
func Recovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				slog.Error("http handler panic recovered", "method", r.Method, "path", r.URL.Path, "error", err)
				http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// HandleChangePassword 校验当前密码并更新为新密码。
// POST /change-password  (body: uid, token, old_password, new_password)
func (s *Server) HandleChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 校验 JWT —— 修改密码必须通过认证。
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	oldPassword := r.FormValue("old_password")
	newPassword := r.FormValue("new_password")

	if oldPassword == "" || newPassword == "" {
		http.Error(w, "old_password and new_password required", http.StatusBadRequest)
		return
	}
	if len(newPassword) < 6 {
		http.Error(w, "new password must be at least 6 characters", http.StatusBadRequest)
		return
	}

	if s.userStore == nil {
		http.Error(w, "user store not available", http.StatusServiceUnavailable)
		return
	}

	u, err := s.userStore.GetByUID(r.Context(), claims.UID)
	if err != nil {
		log.Printf("[server] change-password db error for %s: %v", claims.UID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if u == nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)); err != nil {
		http.Error(w, "invalid current password", http.StatusUnauthorized)
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("[server] bcrypt error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if err := s.userStore.UpdatePassword(r.Context(), claims.UID, string(newHash)); err != nil {
		log.Printf("[server] change-password update error for %s: %v", claims.UID, err)
		http.Error(w, "failed to update password", http.StatusInternalServerError)
		return
	}

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// authenticateRequest 从表单(POST)或查询(GET)参数中提取 uid+token,
// 校验 JWT,并返回认证后的 claims。失败时写入
// HTTP 错误响应并返回 nil。调用方在继续前必须检查 nil。
func (s *Server) authenticateRequest(w http.ResponseWriter, r *http.Request) *jwt.Claims {
	var uid, token string
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form data", http.StatusBadRequest)
			return nil
		}
		uid = r.FormValue("uid")
		token = r.FormValue("token")
	} else {
		uid = r.URL.Query().Get("uid")
		token = r.URL.Query().Get("token")
	}

	if uid == "" || token == "" {
		http.Error(w, "uid and token required", http.StatusUnauthorized)
		return nil
	}

	claims, err := s.jwtMgr.Validate(token)
	if err != nil {
		http.Error(w, "invalid token: "+err.Error(), http.StatusUnauthorized)
		return nil
	}
	if claims.UID != uid {
		http.Error(w, "uid does not match token", http.StatusForbidden)
		return nil
	}
	if reason := s.claimsBlocked(r.Context(), claims); reason != "" {
		http.Error(w, reason, http.StatusUnauthorized)
		return nil
	}
	if s.appAuth != nil && s.appAuth.Mode() != appauth.ModeOff {
		reqAppID, plat, pkg := appauth.ExtractClientIdentity(r)
		if claims.AppID != "" && reqAppID != "" && claims.AppID != reqAppID {
			http.Error(w, appauth.ErrAppMismatch.Error(), http.StatusForbidden)
			return nil
		}
		effectiveAppID := reqAppID
		if effectiveAppID == "" {
			effectiveAppID = claims.AppID
		}
		if _, err := s.appAuth.VerifyClient(r.Context(), effectiveAppID, plat, pkg, "http.api"); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return nil
		}
	}
	return claims
}

// SetAppAuth 绑定多应用准入校验引擎。
func (s *Server) SetAppAuth(e *appauth.Engine) {
	s.appAuth = e
}

// checkClientApp 在登录/注册等未持 Token 入口校验客户端 AppID + 平台包名。
func (s *Server) checkClientApp(w http.ResponseWriter, r *http.Request, source string) (string, bool) {
	appID, plat, pkg := appauth.ExtractClientIdentity(r)
	if s.appAuth == nil || s.appAuth.Mode() == appauth.ModeOff {
		return appID, true
	}
	if _, err := s.appAuth.VerifyClient(r.Context(), appID, plat, pkg, source); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return "", false
	}
	return appID, true
}

// adminAuth 认证请求并检查用户是否为管理员。
// 失败时返回 nil(并已写入 HTTP 错误响应)。
func (s *Server) adminAuth(w http.ResponseWriter, r *http.Request) *jwt.Claims {
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return nil
	}
	if claims.Role != "admin" {
		http.Error(w, "admin access required", http.StatusForbidden)
		return nil
	}
	return claims
}

// HandleOnlineUsers 返回当前在线用户。
func (s *Server) HandleOnlineUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users := s.clients.OnlineUsers(ctx) // 单次调用,下面复用
	data, _ := json.Marshal(map[string]interface{}{
		"count": len(users),
		"users": users,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupCreate 创建新的聊天群。创建者自动成为成员。
// 可选的 'members' 参数(逗号分隔的 UID)用于添加初始成员。
// POST /group/create?uid=alice&token=JWT&name=Dev%20Team&members=bob,charlie
func (s *Server) HandleGroupCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	name := r.FormValue("name")
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}

	// 解析初始成员(逗号分隔的 UID)。
	var members []string
	if membersStr := r.FormValue("members"); membersStr != "" {
		for _, uid := range strings.Split(membersStr, ",") {
			uid = strings.TrimSpace(uid)
			if uid != "" {
				members = append(members, uid)
			}
		}
	}

	g, err := s.groupStore.Create(r.Context(), name, claims.UID, members)
	if err != nil {
		log.Printf("[server] group create error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	memberList := make([]string, 0, len(g.Members))
	for uid := range g.Members {
		memberList = append(memberList, uid)
	}

	// 通知被邀请的成员(跳过自己)。
	if len(members) > 0 {
		s.router.sendGroupNotificationWithMembers(r.Context(), claims.UID, g.ID, "member_joined", memberList)
	}

	data, _ := json.Marshal(map[string]interface{}{
		"group_id":   g.ID,
		"name":       g.Name,
		"owner_uid":  g.OwnerUID,
		"members":    memberList,
		"created_at": g.CreatedAt,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupJoin 将用户加入群。
// POST /group/join?uid=bob&token=JWT&group_id=g_123456
func (s *Server) HandleGroupJoin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	if groupID == "" {
		http.Error(w, "group_id required", http.StatusBadRequest)
		return
	}

	if s.router != nil && s.router.isChatroom(r.Context(), groupID) {
		http.Error(w, ErrChatroomManaged.Error(), http.StatusForbidden)
		return
	}
	if s.router != nil {
		if g, err := s.groupStore.Get(r.Context(), groupID); err == nil && g != nil && !s.router.sameTenant(r.Context(), claims.UID, g.OwnerUID) {
			http.Error(w, "cross-app group join forbidden", http.StatusForbidden)
			return
		}
	}
	if err := s.groupStore.AddMember(r.Context(), groupID, claims.UID); err != nil {
		switch err {
		case ErrGroupNotFound:
			http.Error(w, "group not found", http.StatusNotFound)
		case ErrAlreadyMember:
			http.Error(w, "already a member", http.StatusConflict)
		default:
			log.Printf("[server] group join error: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.router.ForgetGroupMembers(groupID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), claims.UID, groupID, "member_joined")

	data, _ := json.Marshal(map[string]string{"ok": "true"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupInvite 邀请用户入群。只有群主可以邀请他人。
// POST /group/invite?uid=alice&token=JWT&group_id=g_123&target_uid=bob
func (s *Server) HandleGroupInvite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	if groupID == "" {
		http.Error(w, "group_id required", http.StatusBadRequest)
		return
	}
	targetUID := r.FormValue("target_uid")
	if targetUID == "" {
		http.Error(w, "target_uid required", http.StatusBadRequest)
		return
	}
	if targetUID == claims.UID {
		http.Error(w, "cannot invite yourself", http.StatusBadRequest)
		return
	}
	if !s.router.sameTenant(r.Context(), claims.UID, targetUID) {
		http.Error(w, "cross-app invite forbidden", http.StatusForbidden)
		return
	}

	// 只有群主可以邀请成员。
	g, err := s.groupStore.Get(r.Context(), groupID)
	if err != nil {
		http.Error(w, "group not found", http.StatusNotFound)
		return
	}
	if g.IsChatroom() {
		http.Error(w, ErrChatroomManaged.Error(), http.StatusForbidden)
		return
	}
	if g.OwnerUID != claims.UID {
		http.Error(w, "only the group owner can invite members", http.StatusForbidden)
		return
	}

	if err := s.groupStore.AddMember(r.Context(), groupID, targetUID); err != nil {
		switch err {
		case ErrGroupNotFound:
			http.Error(w, "group not found", http.StatusNotFound)
		case ErrAlreadyMember:
			http.Error(w, "user is already a member", http.StatusConflict)
		default:
			log.Printf("[server] group invite error: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.router.ForgetGroupMembers(groupID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), targetUID, groupID, "member_joined")

	data, _ := json.Marshal(map[string]string{"ok": "true"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupLeave 将用户移出群。如果群变为空,则删除该群。
// POST /group/leave?uid=alice&token=JWT&group_id=g_123456
func (s *Server) HandleGroupLeave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	if groupID == "" {
		http.Error(w, "group_id required", http.StatusBadRequest)
		return
	}

	if err := s.groupStore.RemoveMember(r.Context(), groupID, claims.UID); err != nil {
		switch err {
		case ErrGroupNotFound:
			http.Error(w, "group not found", http.StatusNotFound)
		case ErrNotMember:
			http.Error(w, "not a member", http.StatusConflict)
		default:
			log.Printf("[server] group leave error: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.router.ForgetGroupMembers(groupID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), claims.UID, groupID, "member_left")

	data, _ := json.Marshal(map[string]string{"ok": "true"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupKick 允许群主移除成员。
// POST /group/kick?uid=owner&token=JWT&group_id=g_123456&target_uid=bad_member
func (s *Server) HandleGroupKick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	targetUID := r.FormValue("target_uid")
	if groupID == "" || targetUID == "" {
		http.Error(w, "group_id and target_uid required", http.StatusBadRequest)
		return
	}

	// 验证请求者是群主。
	group, err := s.groupStore.Get(r.Context(), groupID)
	if err != nil {
		http.Error(w, "group not found", http.StatusNotFound)
		return
	}
	if group.OwnerUID != claims.UID {
		http.Error(w, "only the group owner can kick members", http.StatusForbidden)
		return
	}

	if err := s.groupStore.RemoveMember(r.Context(), groupID, targetUID); err != nil {
		switch err {
		case ErrGroupNotFound:
			http.Error(w, "group not found", http.StatusNotFound)
		case ErrNotMember:
			http.Error(w, "target user is not a member", http.StatusConflict)
		default:
			log.Printf("[server] group kick error: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.router.ForgetGroupMembers(groupID)

	log.Printf("[server] group %s owner %s kicked %s", groupID, claims.UID, targetUID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), claims.UID, groupID, "member_kicked")

	data, _ := json.Marshal(map[string]string{"ok": "true"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupRename 允许群主修改群名称。
// POST /group/rename?uid=owner&token=JWT&group_id=g_123456&name=New+Name
func (s *Server) HandleGroupRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	newName := strings.TrimSpace(r.FormValue("name"))
	if groupID == "" || newName == "" {
		http.Error(w, "group_id and name required", http.StatusBadRequest)
		return
	}
	if msg := checkShortText(newName, "name"); msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	// 验证请求者是群主。
	group, err := s.groupStore.Get(r.Context(), groupID)
	if err != nil {
		http.Error(w, "group not found", http.StatusNotFound)
		return
	}
	if group.OwnerUID != claims.UID {
		http.Error(w, "only the group owner can rename the group", http.StatusForbidden)
		return
	}

	if err := s.groupStore.UpdateName(r.Context(), groupID, newName); err != nil {
		log.Printf("[server] group rename error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	log.Printf("[server] group %s renamed to %q by %s", groupID, newName, claims.UID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), claims.UID, groupID, "group_renamed")

	data, _ := json.Marshal(map[string]string{"ok": "true", "name": newName})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupTransfer 允许群主将所有权转让给另一成员。
// POST /group/transfer?uid=owner&token=JWT&group_id=g_123456&to_uid=new_owner
func (s *Server) HandleGroupTransfer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groupID := r.FormValue("group_id")
	toUID := r.FormValue("to_uid")
	if groupID == "" || toUID == "" {
		http.Error(w, "group_id and to_uid required", http.StatusBadRequest)
		return
	}

	if claims.UID == toUID {
		http.Error(w, "cannot transfer ownership to yourself", http.StatusBadRequest)
		return
	}

	if err := s.groupStore.TransferOwnership(r.Context(), groupID, claims.UID, toUID); err != nil {
		switch err {
		case ErrGroupNotFound:
			http.Error(w, "group not found", http.StatusNotFound)
		case ErrNotOwner:
			http.Error(w, "only the group owner can transfer ownership", http.StatusForbidden)
		case ErrNotMember:
			http.Error(w, "target user is not a member of this group", http.StatusConflict)
		default:
			log.Printf("[server] group transfer error: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}

	log.Printf("[server] group %s ownership transferred from %s to %s", groupID, claims.UID, toUID)

	// 通过 WebSocket/TCP 通知在线群成员。
	s.router.sendGroupNotification(r.Context(), claims.UID, groupID, "owner_transferred")

	data, _ := json.Marshal(map[string]string{"ok": "true", "owner_uid": toUID})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupMembers 返回群的成员列表。
// GET /group/members?group_id=g_123456&uid=alice&token=JWT
func (s *Server) HandleGroupMembers(w http.ResponseWriter, r *http.Request) {
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}
	_ = claims // 已认证;uid 可能用于将来的访问控制

	groupID := r.URL.Query().Get("group_id")
	if groupID == "" {
		http.Error(w, "group_id required", http.StatusBadRequest)
		return
	}

	members, err := s.groupStore.GetMembers(r.Context(), groupID)
	if err != nil {
		if err == ErrGroupNotFound {
			http.Error(w, "group not found", http.StatusNotFound)
		} else {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}

	aliases, err := s.groupStore.MemberAliases(r.Context(), groupID)
	if err != nil {
		log.Printf("[server] group %s aliases: %v", groupID, err)
		aliases = map[string]string{}
	}

	data, _ := json.Marshal(map[string]interface{}{
		"group_id": groupID,
		"members":  members,
		"aliases":  aliases,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleGroupAlias 设置自己在群里的昵称（群内所有成员可见），空串清除。
// POST /group/alias 表单字段：group_id、alias
func (s *Server) HandleGroupAlias(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}
	groupID := r.FormValue("group_id")
	if groupID == "" {
		http.Error(w, "group_id required", http.StatusBadRequest)
		return
	}
	alias := strings.TrimSpace(r.FormValue("alias"))
	if msg := checkShortText(alias, "alias"); msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if err := s.groupStore.SetMemberAlias(r.Context(), groupID, claims.UID, alias); err != nil {
		switch {
		case errors.Is(err, ErrGroupNotFound):
			http.Error(w, "group not found", http.StatusNotFound)
		case errors.Is(err, ErrNotMember):
			http.Error(w, "not a group member", http.StatusForbidden)
		default:
			log.Printf("[server] group %s alias for %s: %v", groupID, claims.UID, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, map[string]string{"status": "ok", "alias": alias})
}

// HandleGroupList 返回用户所属的所有群。
// GET /group/list?uid=alice&token=JWT
func (s *Server) HandleGroupList(w http.ResponseWriter, r *http.Request) {
	if s.groupStore == nil {
		http.Error(w, "group store not available", http.StatusServiceUnavailable)
		return
	}

	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	groups, err := s.groupStore.GetUserGroups(r.Context(), claims.UID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// 只暴露安全字段(不暴露所有群的内部成员映射)。
	type groupInfo struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		OwnerUID    string `json:"owner_uid"`
		MemberCount int    `json:"member_count"`
		CreatedAt   int64  `json:"created_at"`
	}
	result := make([]groupInfo, 0, len(groups))
	for _, g := range groups {
		result = append(result, groupInfo{
			ID:          g.ID,
			Name:        g.Name,
			OwnerUID:    g.OwnerUID,
			MemberCount: len(g.Members),
			CreatedAt:   g.CreatedAt,
		})
	}

	data, _ := json.Marshal(map[string]interface{}{
		"groups": result,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleUnreadCount 返回用户的各会话未读计数。
// GET /unread?uid=alice&token=JWT
func (s *Server) HandleUnreadCount(w http.ResponseWriter, r *http.Request) {
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	counts := map[string]int64{}
	if s.router.unreadTracker != nil {
		counts = s.router.unreadTracker.GetCounts(r.Context(), claims.UID)
	}

	data, _ := json.Marshal(map[string]interface{}{
		"uid":    claims.UID,
		"counts": counts,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// ---------- 好友管理 HTTP 处理器 ----------

// HandleFriendRequest 发送好友请求。
// POST /friend/request?uid=alice&token=JWT&to_uid=bob
func (s *Server) HandleFriendRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	toUID := r.FormValue("to_uid")
	if toUID == "" {
		http.Error(w, "to_uid required", http.StatusBadRequest)
		return
	}
	if claims.UID == toUID {
		http.Error(w, "cannot friend yourself", http.StatusBadRequest)
		return
	}
	if !s.router.sameTenant(r.Context(), claims.UID, toUID) {
		http.Error(w, "cross-app friend request forbidden", http.StatusForbidden)
		return
	}

	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}

	if err := s.router.friendStore.SendRequest(r.Context(), claims.UID, toUID); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.router.NotifyFriendRequest(r.Context(), claims.UID, claims.Nickname, toUID)

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleFriendAccept 接受待处理的好友请求。
// POST /friend/accept?uid=alice&token=JWT&from_uid=bob
func (s *Server) HandleFriendAccept(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	fromUID := r.FormValue("from_uid")
	if fromUID == "" {
		http.Error(w, "from_uid required", http.StatusBadRequest)
		return
	}

	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}

	if err := s.router.friendStore.AcceptRequest(r.Context(), claims.UID, fromUID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	s.router.NotifyFriendResponse(r.Context(), claims.UID, fromUID, "accept")

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleFriendReject 拒绝待处理的好友请求。
// POST /friend/reject?uid=alice&token=JWT&from_uid=bob
func (s *Server) HandleFriendReject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	fromUID := r.FormValue("from_uid")
	if fromUID == "" {
		http.Error(w, "from_uid required", http.StatusBadRequest)
		return
	}

	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}

	if err := s.router.friendStore.RejectRequest(r.Context(), claims.UID, fromUID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	s.router.NotifyFriendResponse(r.Context(), claims.UID, fromUID, "reject")

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleFriendRemove 删除好友关系。
// POST /friend/remove?uid=alice&token=JWT&friend_uid=bob
func (s *Server) HandleFriendRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	friendUID := r.FormValue("friend_uid")
	if friendUID == "" {
		http.Error(w, "friend_uid required", http.StatusBadRequest)
		return
	}

	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}

	if err := s.router.friendStore.RemoveFriend(r.Context(), claims.UID, friendUID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	s.router.NotifyFriendResponse(r.Context(), claims.UID, friendUID, "remove")

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleFriendRemark 设置给好友的备注（空串清除），只有自己可见。
// POST /friend/remark  表单字段：uid、token、friend_uid、remark
func (s *Server) HandleFriendRemark(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}
	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}
	friendUID := strings.TrimSpace(r.FormValue("friend_uid"))
	if friendUID == "" {
		http.Error(w, "friend_uid required", http.StatusBadRequest)
		return
	}
	remark := strings.TrimSpace(r.FormValue("remark"))
	if msg := checkRemark(remark); msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if err := s.router.friendStore.SetRemark(r.Context(), claims.UID, friendUID, remark); err != nil {
		if errors.Is(err, repo.ErrNotFriends) {
			http.Error(w, "not friends", http.StatusNotFound)
			return
		}
		log.Printf("[server] friend remark %s -> %s: %v", claims.UID, friendUID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "ok", "remark": remark})
}

// HandleFriendList 返回用户的好友和待处理请求。
// GET /friend/list?uid=alice&token=JWT
func (s *Server) HandleFriendList(w http.ResponseWriter, r *http.Request) {
	claims := s.authenticateRequest(w, r)
	if claims == nil {
		return
	}

	if s.router.friendStore == nil {
		http.Error(w, "friend system not available", http.StatusServiceUnavailable)
		return
	}

	friends, err := s.router.friendStore.GetFriends(r.Context(), claims.UID)
	if err != nil {
		log.Printf("[server] friend list error for %s: %v", claims.UID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	requests, err := s.router.friendStore.GetPendingRequests(r.Context(), claims.UID)
	if err != nil {
		log.Printf("[server] pending requests error for %s: %v", claims.UID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	history, err := s.router.friendStore.GetRequestHistory(r.Context(), claims.UID, 100)
	if err != nil {
		log.Printf("[server] request history error for %s: %v", claims.UID, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	for _, f := range friends {
		f.AvatarURL = avatarURL(f.AvatarFileID)
	}
	for _, req := range requests {
		req.AvatarURL = avatarURL(req.AvatarFileID)
	}
	for _, rec := range history {
		rec.AvatarURL = avatarURL(rec.AvatarFileID)
	}
	data, _ := json.Marshal(map[string]interface{}{
		"uid":              claims.UID,
		"friends":          friends,
		"pending_requests": requests,
		"request_history":  history,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleUpload 通过 multipart 表单处理文件/图片上传。
// POST /upload 字段:file、uid、token
// 返回包含 snowflake file_id 的文件元数据 JSON。
func (s *Server) HandleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.objectStore == nil {
		http.Error(w, "object store not available", http.StatusServiceUnavailable)
		return
	}

	// 限制请求体大小。
	if s.maxUpload > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.maxUpload)
	}

	// 在解析 multipart 表单之前校验 JWT。这可以防止
	// 未认证的攻击者通过大文件上传消耗服务器内存。
	uid := r.FormValue("uid")
	token := r.FormValue("token")
	if uid == "" || token == "" {
		http.Error(w, "uid and token required", http.StatusBadRequest)
		return
	}

	claims, err := s.jwtMgr.Validate(token)
	if err != nil {
		http.Error(w, "invalid token: "+err.Error(), http.StatusUnauthorized)
		return
	}
	if claims.UID != uid {
		http.Error(w, "uid does not match token", http.StatusForbidden)
		return
	}

	// 解析 multipart 表单(最大内存等于配置的上传上限)。
	if err := r.ParseMultipartForm(s.maxUpload); err != nil {
		http.Error(w, "file too large or invalid form: "+err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file field required: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	// 读取文件数据。
	data, err := io.ReadAll(file)
	if err != nil {
		log.Printf("[server] upload read error: %v", err)
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}

	// 拒绝空文件。
	if len(data) == 0 {
		http.Error(w, "file is empty", http.StatusBadRequest)
		return
	}

	// 从内容中检测 MIME 类型。
	mime := safeUploadMIME(http.DetectContentType(data))
	fileName := sanitizeFileName(header.Filename)

	// 生成文件 ID。
	fileNum := s.snow.Next()
	fileID := strconv.FormatInt(fileNum, 10)

	// 获取图片尺寸。
	width, height := ImageDimensions(data)

	// 为图片生成缩略图。如果尺寸过大则跳过
	// (解压炸弹防御 —— image.Decode 会分配 W×H×4 字节)。
	var thumbW, thumbH int
	if IsImageMIME(mime) {
		if width > maxImageDim || height > maxImageDim {
			log.Printf("[server] thumbnail skipped for %s: image too large (%dx%d, max %d)",
				fileID, width, height, maxImageDim)
		} else {
			thumb, err := Thumbnail(data)
			if err != nil {
				log.Printf("[server] thumbnail generation for %s failed: %v (uploading original only)", fileID, err)
			} else {
				if err := s.objectStore.Put(r.Context(), thumbKey(fileKey(fileNum)), thumb, "image/jpeg"); err != nil {
					log.Printf("[server] thumbnail upload for %s failed: %v", fileID, err)
				} else {
					thumbW, thumbH = ImageDimensions(thumb)
					log.Printf("[server] thumbnail %s: %dx%d (%d bytes)", fileID, thumbW, thumbH, len(thumb))
				}
			}
		}
	}

	// 将原图上传到对象存储。
	if err := s.objectStore.Put(r.Context(), fileKey(fileNum), data, mime); err != nil {
		log.Printf("[server] upload %s failed: %v", fileID, err)
		// 原图上传失败时清理缩略图。
		if IsImageMIME(mime) {
			_ = s.objectStore.Delete(r.Context(), thumbKey(fileKey(fileNum)))
		}
		http.Error(w, "upload failed", http.StatusInternalServerError)
		return
	}

	log.Printf("[server] upload %s: name=%s size=%d mime=%s dims=%dx%d thumb=%dx%d",
		fileID, fileName, len(data), mime, width, height, thumbW, thumbH)

	s.recordUploadedFile(r.Context(), &repo.File{
		FileID:   fileNum,
		OwnerUID: uid,
		Name:     fileName,
		Size:     int64(len(data)),
		Mime:     mime,
		Width:    width,
		Height:   height,
		HasThumb: thumbW > 0,
	})

	resp, _ := json.Marshal(map[string]interface{}{
		"file_id":      fileID,
		"name":         fileName,
		"size":         len(data),
		"mime":         mime,
		"width":        width,
		"height":       height,
		"thumb_width":  thumbW,
		"thumb_height": thumbH,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(resp)
}

// HandleSearch 对消息内容执行全文搜索。
// GET /search?uid=X&token=Y&q=hello[&peer=Z][&chat_type=1][&msg_type=1][&limit=20]
func (s *Server) HandleSearch(w http.ResponseWriter, r *http.Request) {
	uid := r.URL.Query().Get("uid")
	token := r.URL.Query().Get("token")
	if uid == "" || token == "" {
		http.Error(w, "uid and token required", http.StatusBadRequest)
		return
	}

	claims, err := s.jwtMgr.Validate(token)
	if err != nil {
		http.Error(w, "invalid token: "+err.Error(), http.StatusUnauthorized)
		return
	}
	if claims.UID != uid {
		http.Error(w, "uid does not match token", http.StatusForbidden)
		return
	}

	// 对搜索限流(开销较大的操作)。
	if rl := s.router.checkRateLimit(uid); rl {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		http.Error(w, "q (query) required", http.StatusBadRequest)
		return
	}

	limit := 20
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 50 {
			limit = parsed
		}
	}

	params := &repo.SearchParams{
		UID:   uid,
		Query: query,
		Peer:  r.URL.Query().Get("peer"),
		Limit: limit,
	}
	if ct := r.URL.Query().Get("chat_type"); ct != "" {
		if v, err := strconv.Atoi(ct); err == nil {
			params.ChatType = int32(v)
		}
	}
	if mt := r.URL.Query().Get("msg_type"); mt != "" {
		if v, err := strconv.Atoi(mt); err == nil {
			params.MsgType = int32(v)
		}
	}
	if b := r.URL.Query().Get("before"); b != "" {
		if v, err := strconv.ParseInt(b, 10, 64); err == nil {
			params.Before = v
		}
	}
	if a := r.URL.Query().Get("after"); a != "" {
		if v, err := strconv.ParseInt(a, 10, 64); err == nil {
			params.After = v
		}
	}
	if c := r.URL.Query().Get("cursor"); c != "" {
		if v, err := strconv.ParseInt(c, 10, 64); err == nil {
			params.Cursor = v
		}
	}

	result, err := s.router.Search(r.Context(), params)
	if err != nil {
		log.Printf("[server] search error for %s (q=%q): %v", uid, query, err)
		http.Error(w, "search failed", http.StatusInternalServerError)
		return
	}

	if result == nil {
		result = &repo.SearchResult{}
	}

	data, _ := json.Marshal(map[string]interface{}{
		"query":       query,
		"messages":    result.Messages,
		"total":       result.Count,
		"next_cursor": result.NextCursor,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// GnetHandler 返回 gnet 处理器(gnet 未启用时为 nil)。
func (s *Server) GnetHandler() *GnetHandler {
	return s.gnetHandler
}

// HealthChecker 是检查依赖健康状态的函数。
// 健康时返回 nil,否则返回描述问题的错误。
type HealthChecker func(ctx context.Context) error

// healthCheckers 保存已注册的依赖健康检查。
var healthCheckers = map[string]HealthChecker{}

// RegisterHealthCheck 注册一个具名的健康检查函数。
func RegisterHealthCheck(name string, check HealthChecker) {
	healthCheckers[name] = check
}

// HandleHealth 是 GET /health 的 HTTP 处理器。
// 返回增强状态,包括依赖状态和内存指标。
func (s *Server) HandleHealth(w http.ResponseWriter, r *http.Request) {
	deps := make(map[string]string, len(healthCheckers))
	allHealthy := true
	for name, check := range healthCheckers {
		if err := check(r.Context()); err != nil {
			deps[name] = "unhealthy: " + err.Error()
			allHealthy = false
		} else {
			deps[name] = "ok"
		}
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// 一次性构建响应,然后根据健康状况设置状态。
	status := "ok"
	if !allHealthy {
		status = "degraded"
	}
	data, _ := json.Marshal(map[string]interface{}{
		"status":       status,
		"connections":  s.clients.Count(r.Context()),
		"dependencies": deps,
		"memory": map[string]interface{}{
			"alloc_mb":   int(m.Alloc / 1024 / 1024),
			"goroutines": runtime.NumGoroutine(),
		},
	})

	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// ---------- 管理员处理器 ----------

// HandleAdminStats 返回管理面板所需的系统统计汇总。
// GET /admin/stats?uid=admin&token=JWT
func (s *Server) HandleAdminStats(w http.ResponseWriter, r *http.Request) {
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	_ = claims

	// 复用现有的健康检查基础设施。
	deps := make(map[string]string, len(healthCheckers))
	allHealthy := true
	for name, check := range healthCheckers {
		if err := check(r.Context()); err != nil {
			deps[name] = "unhealthy: " + err.Error()
			allHealthy = false
		} else {
			deps[name] = "ok"
		}
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	status := "ok"
	if !allHealthy {
		status = "degraded"
	}

	onlineUsers := s.onlineUserCount(r.Context())
	totalUsers := 0
	totalMessages := 0
	if s.userStore != nil {
		totalUsers, _ = s.userStore.CountUsers(r.Context())
	}
	if s.msgStore != nil {
		totalMessages, _ = s.msgStore.CountMessages(r.Context())
	}

	data, _ := json.Marshal(map[string]interface{}{
		"status":         status,
		"online_users":   onlineUsers,
		"total_users":    totalUsers,
		"total_messages": totalMessages,
		"dependencies":   deps,
		"memory": map[string]interface{}{
			"alloc_mb":   int(m.Alloc / 1024 / 1024),
			"goroutines": runtime.NumGoroutine(),
		},
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminUsers 返回所有用户的分页列表。
// GET /admin/users?uid=admin&token=JWT&offset=0&limit=50
func (s *Server) HandleAdminUsers(w http.ResponseWriter, r *http.Request) {
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	_ = claims

	if s.userStore == nil {
		http.Error(w, "user store not available", http.StatusServiceUnavailable)
		return
	}

	offset := 0
	limit := 50
	if o := r.URL.Query().Get("offset"); o != "" {
		if v, err := strconv.Atoi(o); err == nil && v >= 0 {
			offset = v
		}
	}
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil && v > 0 && v <= 200 {
			limit = v
		}
	}

	users, total, err := s.userStore.ListUsers(r.Context(), offset, limit)
	if err != nil {
		log.Printf("[server] admin list users error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	views := make([]adminUserView, 0, len(users))
	for _, u := range users {
		views = append(views, newAdminUserView(u))
	}
	data, _ := json.Marshal(map[string]interface{}{
		"users":  views,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminUserDelete 按 UID 删除用户。
// POST /admin/users/delete 表单字段:uid(管理员)、token、target_uid
func (s *Server) HandleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}

	if s.userStore == nil {
		http.Error(w, "user store not available", http.StatusServiceUnavailable)
		return
	}

	targetUID := r.FormValue("target_uid")
	if targetUID == "" {
		http.Error(w, "target_uid required", http.StatusBadRequest)
		return
	}
	if targetUID == claims.UID {
		http.Error(w, "cannot delete yourself", http.StatusBadRequest)
		return
	}

	if err := s.userStore.DeleteUser(r.Context(), targetUID); err != nil {
		log.Printf("[server] admin delete user %s error: %v", targetUID, err)
		http.Error(w, "delete failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.kickUser(context.WithoutCancel(r.Context()), targetUID, kickAccountDeleted)
	s.purgeUserState(context.WithoutCancel(r.Context()), targetUID)

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminUserDisable 禁用或启用用户。禁用后该用户无法登录，已有连接立即下线，
// 未过期的 token 也无法再建立长连接。
// POST /admin/users/disable 表单字段:uid(管理员)、token、target_uid、disabled(true / false)
func (s *Server) HandleAdminUserDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	if s.userStore == nil {
		http.Error(w, "user store not available", http.StatusServiceUnavailable)
		return
	}

	targetUID := r.FormValue("target_uid")
	if targetUID == "" {
		http.Error(w, "target_uid required", http.StatusBadRequest)
		return
	}
	disabled, err := strconv.ParseBool(r.FormValue("disabled"))
	if err != nil {
		http.Error(w, "disabled must be true or false", http.StatusBadRequest)
		return
	}
	if disabled && targetUID == claims.UID {
		http.Error(w, "cannot disable yourself", http.StatusBadRequest)
		return
	}

	if err := s.userStore.UpdateUserDisabled(r.Context(), targetUID, disabled); err != nil {
		log.Printf("[server] admin disable user %s error: %v", targetUID, err)
		if strings.Contains(err.Error(), "not found") {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.forgetAccount(targetUID)
	if disabled {
		s.kickUser(context.WithoutCancel(r.Context()), targetUID, kickAccountDisabled)
	}

	data, _ := json.Marshal(map[string]interface{}{"status": "ok", "disabled": disabled})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminUserCreate 由管理员按邮箱创建普通用户:随机初始密码、跳过验证码、首次登录须改密码。
// POST /admin/users/create 表单字段:uid(管理员)、token、email、nickname(可选)
// 配置了邮件时把密码发到该邮箱;未配置或发送失败时账号仍已创建,响应带 initial_password 供管理员转交。
func (s *Server) HandleAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	if s.userStore == nil {
		http.Error(w, "user store not available", http.StatusServiceUnavailable)
		return
	}
	email, ok := normalizeEmail(r.FormValue("email"))
	if !ok {
		http.Error(w, "invalid email", http.StatusBadRequest)
		return
	}
	nickname := strings.TrimSpace(r.FormValue("nickname"))
	if nickname != "" {
		if msg := checkNickname(nickname); msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
	}

	ctx := r.Context()
	u, password, err := createWithRandomPassword(ctx, s.userStore, email, nickname, "user")
	if err != nil {
		if errors.Is(err, repo.ErrEmailTaken) {
			http.Error(w, "email already registered", http.StatusConflict)
			return
		}
		log.Printf("[server] admin create user %s: %v", maskEmail(email), err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	log.Printf("[server] admin %s created uid=%s email=%s", claims.UID, u.UID, maskEmail(email))

	resp := map[string]interface{}{"status": "ok", "user": newAdminUserView(u), "mailed": false}
	if s.mailer == nil {
		resp["initial_password"] = password
	} else if err := sendInitialPassword(ctx, s.mailer, u, password); err != nil {
		log.Printf("[server] WARNING: sending initial password to %s failed: %v", maskEmail(email), err)
		resp["initial_password"] = password
	} else {
		resp["mailed"] = true
	}
	data, _ := json.Marshal(resp)
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminMessages 返回最近的消息,用于内容审核。
// GET /admin/messages?uid=admin&token=JWT&limit=50&before={ts}
func (s *Server) HandleAdminMessages(w http.ResponseWriter, r *http.Request) {
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	_ = claims

	if s.msgStore == nil {
		http.Error(w, "message store not available", http.StatusServiceUnavailable)
		return
	}

	before := int64(0)
	limit := 50
	if b := r.URL.Query().Get("before"); b != "" {
		if v, err := strconv.ParseInt(b, 10, 64); err == nil {
			before = v
		}
	}
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil && v > 0 && v <= 100 {
			limit = v
		}
	}

	msgs, err := s.msgStore.BrowseMessages(r.Context(), before, limit)
	if err != nil {
		log.Printf("[server] admin browse messages error: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	data, _ := json.Marshal(map[string]interface{}{
		"messages": msgs,
		"limit":    limit,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleAdminConversations 返回某个用户的会话列表（每个会话的最后一条消息）。
// GET /admin/conversations?uid=admin&token=JWT&target_uid=100001&limit=200
func (s *Server) HandleAdminConversations(w http.ResponseWriter, r *http.Request) {
	if s.adminAuth(w, r) == nil {
		return
	}
	store, ok := s.msgStore.(repo.AdminConversationStore)
	if !ok {
		http.Error(w, "message store not available", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	target := q.Get("target_uid")
	if target == "" {
		http.Error(w, "target_uid required", http.StatusBadRequest)
		return
	}
	limit := 200
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	convs, err := store.UserConversations(r.Context(), target, limit)
	if err != nil {
		log.Printf("[server] admin conversations of %s: %v", target, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]interface{}{"conversations": convs})
}

// HandleAdminConversationMessages 返回某个用户某个会话的消息（从新到旧），附发送者资料。
// GET /admin/conversations/messages?uid=admin&token=JWT&target_uid=100001&peer=100002&chat_type=1&before={ts}&limit=50
// chat_type=2 时 peer 为群 ID，返回整个群的消息。
func (s *Server) HandleAdminConversationMessages(w http.ResponseWriter, r *http.Request) {
	if s.adminAuth(w, r) == nil {
		return
	}
	if s.msgStore == nil {
		http.Error(w, "message store not available", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	target, peer := q.Get("target_uid"), q.Get("peer")
	if target == "" || peer == "" {
		http.Error(w, "target_uid and peer required", http.StatusBadRequest)
		return
	}
	before := time.Now().UnixMilli() + 1
	if v, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && v > 0 {
		before = v
	}
	limit := 50
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = v
	}

	var msgs []*proto.Message
	var err error
	if q.Get("chat_type") == "2" {
		msgs, err = s.msgStore.QueryGroupHistory(r.Context(), peer, before, limit)
	} else {
		msgs, err = s.msgStore.QueryHistory(r.Context(), target, peer, before, limit)
	}
	if err != nil {
		log.Printf("[server] admin conversation %s/%s: %v", target, peer, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	users := map[string]map[string]string{}
	if s.userStore != nil {
		seen := map[string]bool{}
		uids := []string{}
		for _, m := range msgs {
			if !seen[m.From] {
				seen[m.From] = true
				uids = append(uids, m.From)
			}
		}
		if len(uids) > 0 {
			found, err := s.userStore.GetUsers(r.Context(), uids)
			if err != nil {
				log.Printf("[server] admin conversation profiles: %v", err)
			}
			for _, u := range found {
				users[u.UID] = map[string]string{"nickname": u.Nickname, "avatar_url": avatarURL(u.AvatarFileID)}
			}
		}
	}
	if msgs == nil {
		msgs = []*proto.Message{}
	}
	writeJSON(w, map[string]interface{}{
		"messages": msgs, "users": users, "limit": limit,
		"title": s.adminConversationTitle(r.Context(), peer, q.Get("chat_type") == "2"),
	})
}

// adminConversationTitle 返回会话标题：群名或对方昵称，查不到时为空（客户端显示 ID）。
func (s *Server) adminConversationTitle(ctx context.Context, peer string, group bool) string {
	if group {
		if s.groupStore == nil {
			return ""
		}
		if g, err := s.groupStore.Get(ctx, peer); err == nil && g != nil {
			return g.Name
		}
		return ""
	}
	if s.userStore == nil {
		return ""
	}
	if u, err := s.userStore.GetByUID(ctx, peer); err == nil && u != nil {
		return u.Nickname
	}
	return ""
}

// HandleAdminMessageDelete 按 ID 删除消息。
// POST /admin/messages/delete 表单字段:uid(管理员)、token、msg_id
func (s *Server) HandleAdminMessageDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims := s.adminAuth(w, r)
	if claims == nil {
		return
	}
	_ = claims

	if s.msgStore == nil {
		http.Error(w, "message store not available", http.StatusServiceUnavailable)
		return
	}

	msgIDStr := r.FormValue("msg_id")
	if msgIDStr == "" {
		http.Error(w, "msg_id required", http.StatusBadRequest)
		return
	}
	msgID, err := strconv.ParseInt(msgIDStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid msg_id", http.StatusBadRequest)
		return
	}

	if err := s.msgStore.DeleteMessage(r.Context(), msgID); err != nil {
		log.Printf("[server] admin delete message %d error: %v", msgID, err)
		http.Error(w, "delete failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	data, _ := json.Marshal(map[string]string{"status": "ok"})
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// HandleWS 定义在 server_ws.go(WebSocket 专用代码)。

// StartGNet 初始化 gnet 处理器并启动 TCP 服务器。
func (s *Server) StartGNet(cfg *configs.Config) error {
	gnetCfg := cfg.Gateway.GNet
	numLoops := gnetCfg.NumEventLoops
	if numLoops <= 0 {
		numLoops = 0 // 为 0 时 gnet 使用 runtime.NumCPU()
	}
	workerPoolSize := gnetCfg.WorkerPoolSize
	if workerPoolSize <= 0 {
		workerPoolSize = 0 // 将在 NewGnetHandler 中取默认值
	}

	ctx := context.Background()
	s.gnetHandler = NewGnetHandler(
		ctx,
		s.router,
		s.clients,
		s.jwtMgr,
		cfg.Gateway.Conn.SendBufSize,
		cfg.Gateway.Conn.MaxMsgSize,
		time.Duration(cfg.Gateway.Heartbeat)*time.Duration(cfg.Gateway.HeartbeatFail),
		workerPoolSize,
	)
	s.gnetHandler.accountBlocked = s.claimsBlocked

	log.Printf("[server] gnet TCP server starting on %s (event-loops=%d)", cfg.Gateway.TCPAddr, numLoops)
	return gnet.Run(s.gnetHandler, fmt.Sprintf("tcp://%s", cfg.Gateway.TCPAddr),
		gnet.WithNumEventLoop(numLoops),
	)
}

// adminUserView 是管理后台里的用户：repo.User 加上头像地址（未设置时为空）。
type adminUserView struct {
	*repo.User
	AvatarURL string `json:"avatar_url"`
}

func newAdminUserView(u *repo.User) adminUserView {
	return adminUserView{User: u, AvatarURL: avatarURL(u.AvatarFileID)}
}
