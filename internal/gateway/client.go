package gateway

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/im/api/proto"
	pb "google.golang.org/protobuf/proto"
)

// Client.Send 返回的哨兵错误。
var (
	ErrSendBufferFull = errors.New("send buffer full")
	ErrClientClosed   = errors.New("client closed")
)

// Client 表示单个连接(经 gnet 的 WebSocket 或原始 TCP)。
type Client struct {
	UID      string
	Nickname string

	// DeviceID / Platform 由客户端在建立连接时上报;老客户端为空。
	DeviceID string
	Platform string
	// AppID 表示该连接所属的多应用 ID。
	AppID string

	transport Transport
	clients   ClientRegistry
	send      chan []byte // 出站消息的缓冲通道
	ping      chan struct{}
	kick      chan []byte // 待写出的 CmdKick;写出后由写循环关闭连接
	closed    chan struct{}
	closeOnce sync.Once

	// 应用层心跳跟踪(两种传输方式共用)。
	lastHeartbeat time.Time
	heartbeatMu   sync.Mutex

	// Foreground 表示该连接对应的 App 是否在前台；默认 true（刚连上通常正在使用）。
	// 由 CmdAppState 更新；推送判定：用户任一设备前台则跳过系统推送。
	foreground   bool
	foregroundMu sync.RWMutex
}

// NewClient 用 Transport 创建 Client 并注册它。
func NewClient(uid, nickname string, transport Transport, clients ClientRegistry, sendBufSize int) *Client {
	return &Client{
		UID:           uid,
		Nickname:      nickname,
		transport:     transport,
		clients:       clients,
		send:          make(chan []byte, sendBufSize),
		ping:          make(chan struct{}, 1),
		kick:          make(chan []byte, 1),
		closed:        make(chan struct{}),
		lastHeartbeat: time.Now(),
		foreground:    true,
	}
}

// SetForeground 更新该连接的前台状态。
func (c *Client) SetForeground(fg bool) {
	c.foregroundMu.Lock()
	c.foreground = fg
	c.foregroundMu.Unlock()
}

// IsForeground 返回该连接是否在前台。
func (c *Client) IsForeground() bool {
	c.foregroundMu.RLock()
	defer c.foregroundMu.RUnlock()
	return c.foreground
}

// SetDevice 记录连接所属设备;需在 Register 之前调用。
func (c *Client) SetDevice(deviceID, platform string) {
	c.DeviceID = sanitizeDeviceField(deviceID, 64)
	c.Platform = strings.ToLower(sanitizeDeviceField(platform, 16))
}

// SetAppID 记录连接所属应用 ID。
func (c *Client) SetAppID(appID string) {
	c.AppID = sanitizeDeviceField(appID, 64)
}

// sanitizeDeviceField 截断并只保留字母、数字、'-'、'_' 、'.',防止日志注入与超长键。
func sanitizeDeviceField(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			break
		}
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Heartbeat 返回最后一次应用层心跳的时间。
func (c *Client) Heartbeat() time.Time {
	c.heartbeatMu.Lock()
	defer c.heartbeatMu.Unlock()
	return c.lastHeartbeat
}

// SetHeartbeat 将心跳时间戳更新为当前时间。
func (c *Client) SetHeartbeat(t time.Time) {
	c.heartbeatMu.Lock()
	defer c.heartbeatMu.Unlock()
	c.lastHeartbeat = t
}

// Send 将序列化后的 protobuf 消息推送到出站通道。
// 如果缓冲区已满或客户端已关闭,则返回错误。
func (c *Client) Send(msg *proto.Message) error {
	data, err := pb.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	select {
	case <-c.closed:
		return ErrClientClosed
	case c.send <- data:
		return nil
	default:
		return ErrSendBufferFull
	}
}

// Close 关闭客户端连接并通知写循环退出。
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.transport.Close()
	})
}

// kickFlushTimeout 是 Kick 等写循环送出 CmdKick 的上限,超时直接关闭连接。
const kickFlushTimeout = 2 * time.Second

// Kick 通知客户端下线(CmdKick,reason 为内容)并关闭连接。
// 通知由写循环写出后再关闭:Send 后立即 Close 会让通知还在队列里连接就断了,
// 客户端只看到断线、拿着仍有效的 token 重连,多设备互踢就变成了来回静默顶号。
func (c *Client) Kick(reason string) {
	data, err := pb.Marshal(&proto.Message{Cmd: proto.CmdKick, Content: reason})
	if err != nil {
		c.Close()
		return
	}
	select {
	case <-c.closed:
	case c.kick <- data:
		time.AfterFunc(kickFlushTimeout, c.Close)
	default:
		// 已在踢下线流程中。
	}
}

// SendPing 请求写循环发送一次传输层保活信号(WebSocket 为 Ping 帧)。
// 非阻塞:若写循环忙则跳过本次 ping(保活是尽力而为的)。
func (c *Client) SendPing() {
	select {
	case c.ping <- struct{}{}:
	default:
	}
}

// WriteLoop 排空 send 通道并写入 transport。
// 该 goroutine 取代了旧的 writePump —— 与传输方式无关。
// 它同时也是唯一的写者 goroutine:数据帧与 ping 控制帧都经由这里串行
// 写入,避免对同一底层连接并发写(gorilla/websocket 不允许并发写)。
func (c *Client) WriteLoop() {
	for {
		select {
		case <-c.closed:
			return
		case data := <-c.kick:
			if err := c.transport.Write(data); err != nil {
				log.Printf("[client] kick write error uid=%s: %v", c.UID, err)
			}
			c.Close()
			return
		case data, ok := <-c.send:
			if !ok {
				return
			}
			if err := c.transport.Write(data); err != nil {
				log.Printf("[client] write error uid=%s: %v", c.UID, err)
				return
			}
		case <-c.ping:
			if err := c.transport.Ping(); err != nil {
				log.Printf("[client] ping error uid=%s: %v", c.UID, err)
				return
			}
		}
	}
}

// readPump 已移除 —— WebSocket 专用的 readPump 位于 server_ws.go。
// gnet 的 React 回调替代了 TCP 连接的 readPump。

// writePump 已移除 —— 两种传输方式均由 WriteLoop 取代。
// WebSocket 的 ping/pong 逻辑位于 wsPingLoop(server_ws.go)。
