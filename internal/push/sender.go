package push

import "context"

// Notification 发给厂商的载荷。
type Notification struct {
	Title string
	Body  string
	Data  map[string]string
}

// SendResult 单次投递结果。
type SendResult struct {
	Unregistered bool  // token 失效，应删除
	Err          error // 其它错误
}

// Sender 向某一 provider 发推送。
type Sender interface {
	Provider() string
	Send(ctx context.Context, deviceToken string, n Notification) SendResult
}

// NoopSender 未配置凭证时使用。
type NoopSender struct{ Name string }

// Provider 实现 Sender。
func (s NoopSender) Provider() string { return s.Name }

// Send 实现 Sender。
func (s NoopSender) Send(context.Context, string, Notification) SendResult {
	return SendResult{}
}
