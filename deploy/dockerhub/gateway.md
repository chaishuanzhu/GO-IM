# GO-IM Gateway

[GO-IM](https://github.com/chaishuanzhu/GO-IM) 的连接层：WebSocket / 原生 TCP 长连接、HTTP API（邮箱验证码注册与登录、用户资料与头像、好友与群组、文件上传、表情包、搜索、管理后台）、消息路由、在线状态、多端同时在线（`auth.multi_device`）与多网关转发；离线 / 后台推送（FCM / APNs，`CmdAppState` 区分前台）；以及供其他应用接入的服务端 API（`/server/v1/*`：导入用户、签发令牌、群 / 聊天室、消息与信令）和 webhook。

- 源码：https://github.com/chaishuanzhu/GO-IM
- 客户端下载 / 项目介绍：https://go-im.dl.chaisz.com/
- 配套镜像：[`870027381/go-im-logic`](https://hub.docker.com/r/870027381/go-im-logic)（业务层）

## 标签

| 标签 | 说明 |
|------|------|
| `latest` | 最新发布版本 |
| `2.2.0` 等 | 固定版本，与 GitHub Release `v2.2.0` 对应，生产环境建议使用 |
| `sha-<commit>` | 某次提交的构建 |

均为多架构镜像：`linux/amd64`、`linux/arm64`。

## 单独运行

```bash
docker run -d --name gateway \
  -p 8080:8080 -p 8081:8081 \
  -v $(pwd)/config.json:/etc/im/config.json:ro \
  870027381/go-im-gateway:latest
```

把 `config.json` 里 MySQL、Redis、Kafka、对象存储、Logic 的地址改成你自己的服务；不需要的依赖设 `enabled: false` 或留空地址，对应功能降级为内存实现。

HTTP 接口文档（Swagger UI）在 `http://<host>:8080/swagger/`，由 `stability.swagger_enabled` 控制（默认开启，生产环境建议关闭）。

<!-- DEPLOY -->
