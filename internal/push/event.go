package push

import "github.com/im/api/proto"

// Event 是一条待推送通知（入队到 Redis Stream / 内存队列）。
type Event struct {
	UID      string `json:"uid"`
	MsgID    int64  `json:"msg_id"`
	From     string `json:"from"`
	Conv     string `json:"conv"` // 会话键：单聊对端 UID 或群 ID
	Preview  string `json:"preview"`
	Title    string `json:"title"`
	ChatType int32  `json:"chat_type"`
	Cmd      int32  `json:"cmd"`
}

// ShouldNotify 判断该离线消息是否应触发推送。
func ShouldNotify(msg *proto.Message) bool {
	if msg == nil {
		return false
	}
	switch msg.Cmd {
	case proto.CmdChat, proto.CmdFile, proto.CmdForward, proto.CmdRecall:
		return true
	default:
		return false
	}
}

// ConversationKey 推送折叠与点击跳转用的会话 ID。
func ConversationKey(msg *proto.Message, recipientUID string) string {
	if msg == nil {
		return ""
	}
	if msg.ChatType == proto.ChatTypeGroup || len(msg.To) > 2 && msg.To[:2] == "g_" {
		return msg.To
	}
	// 单聊：会话对端是发送方（对接收者而言）。
	if msg.From != "" && msg.From != recipientUID {
		return msg.From
	}
	return msg.To
}

// PreviewFor 生成推送正文摘要。
func PreviewFor(msg *proto.Message, includeBody bool) string {
	if msg == nil {
		return ""
	}
	if msg.Cmd == proto.CmdRecall {
		return "撤回了一条消息"
	}
	switch msg.MsgType {
	case proto.MsgTypeImage:
		return "[图片]"
	case proto.MsgTypeVoice:
		return "[语音]"
	case proto.MsgTypeVideo:
		return "[视频]"
	case proto.MsgTypeFile:
		return "[文件]"
	case proto.MsgTypeSticker:
		return "[表情]"
	}
	if !includeBody {
		return "发来一条新消息"
	}
	c := msg.Content
	if len([]rune(c)) > 80 {
		r := []rune(c)
		return string(r[:80]) + "…"
	}
	if c == "" {
		return "发来一条新消息"
	}
	return c
}
