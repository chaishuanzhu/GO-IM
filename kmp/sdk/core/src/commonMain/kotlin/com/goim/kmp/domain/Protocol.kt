package com.goim.kmp.domain

import com.goim.kmp.model.ChatType
import com.goim.kmp.model.Message

/** Pipeline 按 cmd 分派出的入站事件（对应 iOS `InboundEvent`）。 */
sealed interface InboundEvent {
    data class MessageReceived(val message: Message) : InboundEvent

    data class Ack(val seq: Long, val msgId: Long) : InboundEvent

    /** 被服务端下线；[reason] 为 CmdKick 的内容，如 [KICK_ACCOUNT_DISABLED]。 */
    data class Kick(val reason: String = "") : InboundEvent {
        companion object {
            const val KICK_ACCOUNT_DISABLED = "account disabled"
            const val KICK_ACCOUNT_DELETED = "account deleted"
        }
    }

    /** 自己在其他设备上读完了该会话：本机清零未读。 */
    data class ReadSynced(val conversationId: String) : InboundEvent

    /** 服务端返回的未读数：key 为对端 UID 或群 ID。 */
    data class Unread(val counts: Map<String, Int>) : InboundEvent

    /** CmdHistory 完成帧；`delivered` 为本页条数。 */
    data class HistoryFinished(val delivered: Int) : InboundEvent

    /** 他人发来的好友请求（在线推送或离线补发）。 */
    data class FriendRequestReceived(val fromUid: String, val nickname: String?, val timestampMs: Long) : InboundEvent

    /** 自己发出 CmdFriendRequest 后网关的回执；[error] 为 null 表示已送达。 */
    data class FriendRequestResult(val peerUid: String, val error: String?) : InboundEvent

    /** 对方处理了我发出的好友请求；[removed] 表示对方删除了与我的好友关系。 */
    data class FriendResponded(val peerUid: String, val accepted: Boolean, val removed: Boolean = false) : InboundEvent

    /**
     * 在线-only 信令（CmdSignal）；不落库、无 ACK/未读。
     * [type] 为 `"<ns>.<name>"`（如 `paircast.playback`）；[dataJson] 为 `data` 字段的 JSON 文本。
     */
    data class Signal(
        val from: String,
        val to: String,
        val chatType: ChatType,
        val type: String,
        val dataJson: String,
        val msgId: Long = 0L,
        val timestampMs: Long = 0L,
    ) : InboundEvent
}

/** 出站信封（对应 iOS `OutboundEnvelope`）。 */
sealed interface OutboundEnvelope {
    data class Chat(val message: Message) : OutboundEnvelope

    data class File(val message: Message) : OutboundEnvelope

    data object Offline : OutboundEnvelope

    data class History(val peer: String, val before: Long?, val limit: Int, val chatType: ChatType) : OutboundEnvelope

    data class ReadReceipt(val to: String, val chatType: ChatType) : OutboundEnvelope

    data object UnreadCount : OutboundEnvelope

    data object Heartbeat : OutboundEnvelope

    data class FriendRequest(val to: String) : OutboundEnvelope

    data class FriendResponse(val to: String, val accept: Boolean) : OutboundEnvelope

    /**
     * 在线-only 信令；[dataJson] 写入 content 的 `data`（须为合法 JSON，默认 `{}`）。
     * [chatType] 为 [ChatType.SINGLE] 时 [to] 为 uid；否则为群/聊天室 ID。
     */
    data class Signal(
        val to: String,
        val type: String,
        val dataJson: String = "{}",
        val chatType: ChatType = ChatType.GROUP,
    ) : OutboundEnvelope

    /** 前后台状态：content 为 `foreground` / `background`。 */
    data class AppState(val foreground: Boolean) : OutboundEnvelope
}
