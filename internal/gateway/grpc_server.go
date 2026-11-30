package gateway

import (
	"context"
	"fmt"
	"log"
	"net"

	"github.com/im/api/proto"
	"google.golang.org/grpc"
)

// GrpcGatewayServer 实现 proto.GatewayServer,用于网关间的消息转发。
// 当对端 Gateway 向本节点转发消息时,该处理器尝试本地投递;
// 如果目标未在本节点连接,则消息存入离线存储。
type GrpcGatewayServer struct {
	proto.UnimplementedGatewayServer
	clients ClientRegistry
	offline OfflineStore
	nodeID  string

	// onlineOnly 判断消息是否只投在线连接（不转存离线）；nil 时只看 IsTransient。
	onlineOnly func(context.Context, *proto.Message) bool

	// pushNotify 本节点在线投递成功后尝试系统推送（无前台设备才发）。
	pushNotify func(ctx context.Context, uid string, msg *proto.Message)
}

// SetOnlineOnly 设置只投在线连接的判断（Router.OnlineOnly，含聊天室消息）。
func (s *GrpcGatewayServer) SetOnlineOnly(fn func(context.Context, *proto.Message) bool) {
	s.onlineOnly = fn
}

// SetOfflineStore 替换离线存储（与 Router 同步挂接推送钩子）。
func (s *GrpcGatewayServer) SetOfflineStore(offline OfflineStore) {
	if offline != nil {
		s.offline = offline
	}
}

// SetPushNotify 注入系统推送回调（与 Router 一致）。
func (s *GrpcGatewayServer) SetPushNotify(fn func(ctx context.Context, uid string, msg *proto.Message)) {
	s.pushNotify = fn
}

func (s *GrpcGatewayServer) isOnlineOnly(ctx context.Context, msg *proto.Message) bool {
	if s.onlineOnly != nil {
		return s.onlineOnly(ctx, msg)
	}
	return msg.IsTransient()
}

// NewGrpcGatewayServer 创建一个 GrpcGatewayServer,
// 由给定的连接注册表和离线存储提供支持。
func NewGrpcGatewayServer(clients ClientRegistry, offline OfflineStore, nodeID string) *GrpcGatewayServer {
	return &GrpcGatewayServer{
		clients: clients,
		offline: offline,
		nodeID:  nodeID,
	}
}

// ForwardMessage 处理来自对端的网关间消息转发请求。
// 它尝试将消息投递给本地连接的客户端;如果目标离线,
// 消息将被存储以便稍后投递。
func (s *GrpcGatewayServer) ForwardMessage(ctx context.Context, req *proto.ForwardRequest) (*proto.ForwardResponse, error) {
	if req.Message == nil {
		return &proto.ForwardResponse{Delivered: false, Error: "message is nil"}, nil
	}
	if req.Uid == "" {
		return &proto.ForwardResponse{Delivered: false, Error: "uid is empty"}, nil
	}

	// 踢下线:关闭该用户在本节点的所有连接(Content 为原因)。
	if req.Message.Cmd == proto.CmdKick {
		conns := s.clients.GetAll(ctx, req.Uid)
		for _, c := range conns {
			c.Kick(req.Message.Content)
		}
		return &proto.ForwardResponse{Delivered: len(conns) > 0}, nil
	}

	// 路由时信任转发网关提供的 req.Uid,但保留
	// 原始 message.To 用于显示。
	if targets := s.clients.GetAll(ctx, req.Uid); len(targets) > 0 {
		var sendErr error
		for _, target := range targets {
			if err := target.Send(req.Message); err != nil {
				sendErr = err
			}
		}
		if sendErr != nil && s.isOnlineOnly(ctx, req.Message) {
			return &proto.ForwardResponse{Delivered: false, Error: sendErr.Error()}, nil
		}
		if sendErr != nil {
			// 有设备在线但发送缓冲区已满 —— 转存离线(客户端按 msg_id 去重)。
			s.offline.StoreOffline(ctx, req.Uid, req.Message)
			log.Printf("[grpc-server] node=%s: target %s online but send failed, stored offline: %v",
				s.nodeID, req.Uid, sendErr)
			return &proto.ForwardResponse{Delivered: false, Error: sendErr.Error()}, nil
		}
		if s.pushNotify != nil {
			s.pushNotify(ctx, req.Uid, req.Message)
		}
		return &proto.ForwardResponse{Delivered: true}, nil
	}

	if s.isOnlineOnly(ctx, req.Message) {
		return &proto.ForwardResponse{Delivered: false, Error: "target not locally connected, online-only message dropped"}, nil
	}

	// 目标未在本节点连接 —— 转存离线。
	s.offline.StoreOffline(ctx, req.Uid, req.Message)
	log.Printf("[grpc-server] node=%s: target %s not connected, stored offline", s.nodeID, req.Uid)
	return &proto.ForwardResponse{Delivered: false, Error: "target not locally connected, stored offline"}, nil
}

// StartGrpcServer 启动监听 addr 的 gRPC 服务器,注册
// Gateway 服务处理器,并返回服务器。生命周期由调用方负责
// (关闭时调用 GracefulStop)。
func StartGrpcServer(addr string, handler proto.GatewayServer) (*grpc.Server, error) {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("grpc listen on %s: %w", addr, err)
	}

	srv := grpc.NewServer()
	proto.RegisterGatewayServer(srv, handler)

	go func() {
		log.Printf("[grpc-server] listening on %s", addr)
		if err := srv.Serve(lis); err != nil {
			log.Printf("[grpc-server] serve error: %v", err)
		}
	}()

	return srv, nil
}
