// Package imserver 是 GO-IM 服务端 API（/server/v1/*）的 Go 客户端，供接入方业务后端使用：
// 导入用户、签发 / 吊销 IM 令牌、管理群、发消息与瞬时信令、校验客户端令牌，以及校验 webhook 回调签名。
//
//	c := imserver.New("https://im.example.com", "myapp", os.Getenv("IM_APP_SECRET"))
//	u, _ := c.ImportUser(ctx, imserver.ImportUser{ExternalID: "42", Nickname: "Alice"})
//	tok, _ := c.IssueToken(ctx, imserver.External("42"), 24*time.Hour)
package imserver

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 签名与 API Key 请求头，与服务端一致。
const (
	HeaderAppID     = "X-App-Id"
	HeaderKeyID     = "X-Key-Id"
	HeaderAPIKey    = "X-Api-Key"
	HeaderTimestamp = "X-Timestamp"
	HeaderNonce     = "X-Nonce"
	HeaderSignature = "X-Signature"
)

// Sign 计算请求签名：hex(HMAC-SHA256(secret, METHOD "\n" PATH "\n" TIMESTAMP "\n" NONCE "\n" BODY))。
func Sign(secret, method, path, timestamp, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	io.WriteString(mac, method+"\n"+path+"\n"+timestamp+"\n"+nonce+"\n")
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Client 调用服务端 API，可并发使用。
type Client struct {
	baseURL string
	appID   string
	keyID   string // 可选：指定多 Key 轮换时的 key_id
	secret  string
	apiKey  string // 非空时使用简化 X-Api-Key 模式（<key_id>.<secret>）
	// HTTP 默认超时 10 秒，可替换。
	HTTP *http.Client
	now  func() time.Time
}

// New 创建 HMAC-SHA256 签名客户端，baseURL 为网关地址（如 https://im.example.com）。
func New(baseURL, appID, secret string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		appID:   appID,
		secret:  secret,
		HTTP:    &http.Client{Timeout: 10 * time.Second},
		now:     time.Now,
	}
}

// NewWithAPIKey 创建简化 API Key 模式客户端（apiKey 形如 "<key_id>.<secret>"）。
func NewWithAPIKey(baseURL, appID, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		appID:   appID,
		apiKey:  apiKey,
		HTTP:    &http.Client{Timeout: 10 * time.Second},
		now:     time.Now,
	}
}

// WithKeyID 指定 HMAC 签名对应的 Key ID（多 Key 并存轮换时推荐设置）。
func (c *Client) WithKeyID(keyID string) *Client {
	c.keyID = keyID
	return c
}

// APIError 是服务端返回的非 2xx 响应。
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("imserver: %d %s", e.Status, e.Message) }

// IsNotFound 报告错误是否为 404（用户或群不存在）。
func IsNotFound(err error) bool {
	e, ok := err.(*APIError)
	return ok && e.Status == http.StatusNotFound
}

func nonce() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	fullPath := "/server/v1/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+fullPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderAppID, c.appID)
	if c.apiKey != "" {
		req.Header.Set(HeaderAPIKey, c.apiKey)
	} else {
		if c.keyID != "" {
			req.Header.Set(HeaderKeyID, c.keyID)
		}
		ts := strconv.FormatInt(c.now().Unix(), 10)
		n := nonce()
		req.Header.Set(HeaderTimestamp, ts)
		req.Header.Set(HeaderNonce, n)
		req.Header.Set(HeaderSignature, Sign(c.secret, http.MethodPost, fullPath, ts, n, body))
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = strings.TrimSpace(string(data))
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// UserRef 用 IM uid 或接入方 external_id 指定用户。
type UserRef struct {
	UID        string `json:"uid,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
}

// UID 按 IM 用户 ID 引用用户。
func UID(uid string) UserRef { return UserRef{UID: uid} }

// External 按接入方用户 ID 引用用户。
func External(id string) UserRef { return UserRef{ExternalID: id} }

// User 是 IM 用户。
type User struct {
	UID          string `json:"uid"`
	ExternalID   string `json:"external_id,omitempty"`
	Nickname     string `json:"nickname"`
	AvatarFileID int64  `json:"avatar_file_id,omitempty"`
	Disabled     bool   `json:"disabled"`
	Created      bool   `json:"created,omitempty"`
}

// ImportUser 是导入参数；Nickname / AvatarFileID 为 nil 表示不修改。
type ImportUser struct {
	ExternalID   string  `json:"external_id"`
	Nickname     *string `json:"nickname,omitempty"`
	AvatarFileID *int64  `json:"avatar_file_id,omitempty"`
}

// String 返回字符串指针，便于填写可选字段。
func String(s string) *string { return &s }

// Int64 返回 int64 指针，便于填写可选字段（AvatarFileID 传 0 清除头像）。
func Int64(v int64) *int64 { return &v }

// ImportUser 按 external_id 创建或更新用户。
func (c *Client) ImportUser(ctx context.Context, u ImportUser) (*User, error) {
	var out User
	if err := c.post(ctx, "users/import", u, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ImportUsers 批量导入（每次 ≤ 100）。
func (c *Client) ImportUsers(ctx context.Context, users []ImportUser) ([]User, error) {
	var out struct {
		Users []User `json:"users"`
	}
	if err := c.post(ctx, "users/import", map[string]any{"users": users}, &out); err != nil {
		return nil, err
	}
	return out.Users, nil
}

// Token 是签发的 IM 令牌。
type Token struct {
	UID       string `json:"uid"`
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}

// IssueToken 签发 IM 令牌，ttl 为 0 用服务端上限。
func (c *Client) IssueToken(ctx context.Context, user UserRef, ttl time.Duration) (*Token, error) {
	var out Token
	err := c.post(ctx, "users/token", struct {
		UserRef
		TTLSeconds int64 `json:"ttl_seconds,omitempty"`
	}{user, int64(ttl / time.Second)}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeTokens 吊销用户的全部令牌并踢下线，返回新的令牌版本。
func (c *Client) RevokeTokens(ctx context.Context, user UserRef) (int64, error) {
	var out struct {
		TokenVersion int64 `json:"token_version"`
	}
	err := c.post(ctx, "users/revoke", user, &out)
	return out.TokenVersion, err
}

// SetUserDisabled 禁用或启用用户。
func (c *Client) SetUserDisabled(ctx context.Context, user UserRef, disabled bool) error {
	return c.post(ctx, "users/disable", struct {
		UserRef
		Disabled bool `json:"disabled"`
	}{user, disabled}, nil)
}

// DeleteUser 删除用户。
func (c *Client) DeleteUser(ctx context.Context, user UserRef) error {
	return c.post(ctx, "users/delete", user, nil)
}

// Group 是群。
type Group struct {
	ID        string   `json:"group_id"`
	Name      string   `json:"name"`
	OwnerUID  string   `json:"owner_uid"`
	Type      string   `json:"type"` // GroupTypeGroup 或 GroupTypeChatroom
	Members   []string `json:"members"`
	CreatedAt int64    `json:"created_at"`
}

// 群类型。
const (
	GroupTypeGroup = "group"
	// GroupTypeChatroom 是聊天室：成员只能由服务端 API 管理，消息只推给在线成员
	// （不进离线、不计未读），也不出现在成员的群列表里。适合直播间、观影房间这类临时房间。
	GroupTypeChatroom = "chatroom"
)

// CreateGroup 建群，owner 自动成为成员。
func (c *Client) CreateGroup(ctx context.Context, name string, owner UserRef, members []UserRef) (*Group, error) {
	return c.createGroup(ctx, name, owner, members, GroupTypeGroup)
}

// CreateChatroom 建聊天室（GroupTypeChatroom），owner 自动成为成员。
func (c *Client) CreateChatroom(ctx context.Context, name string, owner UserRef, members []UserRef) (*Group, error) {
	return c.createGroup(ctx, name, owner, members, GroupTypeChatroom)
}

func (c *Client) createGroup(ctx context.Context, name string, owner UserRef, members []UserRef, typ string) (*Group, error) {
	var out Group
	err := c.post(ctx, "groups/create", map[string]any{"name": name, "owner": owner, "members": members, "type": typ}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetGroup 返回群信息与成员；群不存在时 IsNotFound(err) 为 true。
func (c *Client) GetGroup(ctx context.Context, groupID string) (*Group, error) {
	var out Group
	if err := c.post(ctx, "groups/get", map[string]string{"group_id": groupID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddGroupMembers 拉人进群，返回实际加入的 UID。
func (c *Client) AddGroupMembers(ctx context.Context, groupID string, users []UserRef) ([]string, error) {
	var out struct {
		Added []string `json:"added"`
	}
	err := c.post(ctx, "groups/members/add", map[string]any{"group_id": groupID, "users": users}, &out)
	return out.Added, err
}

// RemoveGroupMembers 移出群成员，返回实际移出的 UID。
func (c *Client) RemoveGroupMembers(ctx context.Context, groupID string, users []UserRef) ([]string, error) {
	var out struct {
		Removed []string `json:"removed"`
	}
	err := c.post(ctx, "groups/members/remove", map[string]any{"group_id": groupID, "users": users}, &out)
	return out.Removed, err
}

// DismissGroup 解散群。
func (c *Client) DismissGroup(ctx context.Context, groupID string) error {
	return c.post(ctx, "groups/dismiss", map[string]string{"group_id": groupID}, nil)
}

// Message 是发消息参数：To 与 GroupID 二选一；From 为 nil 时以系统身份 sys:<app_id> 发送。
type Message struct {
	From    *UserRef `json:"from,omitempty"`
	To      *UserRef `json:"to,omitempty"`
	GroupID string   `json:"group_id,omitempty"`
	MsgType int32    `json:"msg_type,omitempty"`
	Content string   `json:"content"`
}

// SentMessage 是已发送的消息。
type SentMessage struct {
	MsgID     int64  `json:"msg_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	ChatType  int32  `json:"chat_type"`
	Timestamp int64  `json:"timestamp"`
}

// SendMessage 发送持久消息。
func (c *Client) SendMessage(ctx context.Context, m Message) (*SentMessage, error) {
	var out SentMessage
	if err := c.post(ctx, "messages/send", m, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Signal 是瞬时信令参数：Type 形如 "<ns>.<name>"，Data 会被编码为 JSON。
type Signal struct {
	From    *UserRef `json:"from,omitempty"`
	To      *UserRef `json:"to,omitempty"`
	GroupID string   `json:"group_id,omitempty"`
	Type    string   `json:"type"`
	Data    any      `json:"data,omitempty"`
}

// SendSignal 把信令投递给在线连接（不持久化）。
func (c *Client) SendSignal(ctx context.Context, s Signal) error {
	return c.post(ctx, "signals/send", s, nil)
}

// TokenInfo 是令牌校验结果。
type TokenInfo struct {
	Valid      bool   `json:"valid"`
	Reason     string `json:"reason,omitempty"`
	UID        string `json:"uid,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	Nickname   string `json:"nickname,omitempty"`
	Role       string `json:"role,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
}

// VerifyToken 校验客户端提交的 IM 令牌；令牌无效时 err 为 nil、Valid 为 false。
func (c *Client) VerifyToken(ctx context.Context, token string) (*TokenInfo, error) {
	var out TokenInfo
	if err := c.post(ctx, "tokens/verify", map[string]string{"token": token}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// 举报状态。
const (
	ReportPending = "pending"
	ReportIgnored = "ignored"
	ReportBanned  = "banned"
)

// Report 是用户在 IM 里提交的举报；Reporter / Target 在用户已删除时只有 UID。
type Report struct {
	ID        int64  `json:"id"`
	MessageID string `json:"message_id,omitempty"`
	Context   string `json:"context,omitempty"`
	Content   string `json:"content"`
	Status    string `json:"status"`
	HandledBy string `json:"handled_by,omitempty"`
	CreatedAt int64  `json:"created_at"`
	HandledAt int64  `json:"handled_at,omitempty"`
	Reporter  User   `json:"reporter"`
	Target    User   `json:"target"`
}

// ReportList 是一页举报。Pending 是全部待处理条数。
type ReportList struct {
	Reports []Report `json:"reports"`
	Total   int      `json:"total"`
	Pending int      `json:"pending"`
}

// ListReports 分页列出举报（新的在前）；status 为 pending（默认）、handled 或 all，limit ≤ 200。
func (c *Client) ListReports(ctx context.Context, status string, offset, limit int) (*ReportList, error) {
	var out ReportList
	err := c.post(ctx, "reports/list", map[string]any{"status": status, "offset": offset, "limit": limit}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetReport 返回一条举报；不存在时 IsNotFound(err) 为 true。
func (c *Client) GetReport(ctx context.Context, id int64) (*Report, error) {
	var out Report
	if err := c.post(ctx, "reports/get", map[string]any{"id": id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveReport 处理举报：action 为 "ignore" 或 "ban"。ban 禁用被举报的 IM 账号，并把针对他的其他待处理举报
// 一并标记为已封禁；handledBy 为空时记为 sys:<app_id>。返回举报的新状态。
func (c *Client) ResolveReport(ctx context.Context, id int64, action, handledBy string) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	err := c.post(ctx, "reports/resolve", map[string]any{"id": id, "action": action, "handled_by": handledBy}, &out)
	return out.Status, err
}
