<p align="center">
    <a href="https://openim.io">
        <img src="./assets/openim-logo.gif" width="60%" height="30%"/>
    </a>
</p>

<div align="center">


</div>


## :busts_in_silhouette: 加入我们的社区


## Ⓜ️ 关于 OpenMeeting

OpenMeeting是一个使用Golang开发的开源实时音视频会议系统。OpenMeeting提供了用户管理、会议管理、音视频收发、即刻会议、预约会议、共享屏幕等功能，旨在为用户提供便捷的远程会议体验。它类似于Zoom和腾讯会议，同时支持私有化部署，确保企业和个人用户的数据安全和隐私。


[//]: # (![App-OpenMeeting 关系]&#40;./assets/open-meeting-design.png&#41;)

## 🌐 OpenMeetingServer 介绍

+ **OpenMeetingServer** 的特点包括：
    - 立即会议：用户可以随时创建即时会议，邀请他人加入，进行高效的远程沟通。
    - 预约会议：支持预约未来的会议，设置会议时间和参与者，系统会在会议开始前提醒用户。
    - 共享屏幕：用户可以在会议中共享自己的屏幕，便于演示和协作。
    - 高质量音视频：提供高质量的音视频传输，确保会议流畅进行。
    - 多平台支持：支持多种操作系统，包括Windows、macOS、Linux等。
    - 微服务架构：支持集群模式，包括网关(gateway)和多个rpc服务。
    - 多样的部署方式：支持源代码、Kubernetes或Docker部署。

### 增强的业务功能：

+ **REST API**：为业务系统提供REST API，提供给客户端接口接入。

+ **RPC API**：通过grpc为API提供相应的服务，包括user和meeting，扩展更多的业务形态。

[//]: # (  ![整体架构]&#40;./assets/architecture-layers.png&#41;)



## :rocket: 快速入门

为了便于用户体验，我们提供了多种部署解决方案，您可以根据以下列表选择适合您的部署方式：

[//]: # (+ **[源代码部署指南]&#40;https://github.com/openimsdk/openmeeting-server/blob/main/deployments/deployment_zh_CN.md&#41;**)
### 源代码部署

#### 1. 下载源码

```bash
git clone https://github.com/openimsdk/openmeeting-server.git && cd openmeeting-server
```


#### 2. 部署相关依赖组件(Etcd, MongoDB, Redis, LiveKit)
```bash
# 安装依赖组件
docker compose up -d

# 检查相关依赖组件是否正常运行
docker ps
```

#### 3. 设置外部IP
```bash
将 `config/livekit.yml` 的 `url` 设置为公开信令网关，例如终止 TLS 后的 `wss://meeting.example.com`。
Modify the `node_ip` 在 `components/livekit/config/livekit.yml` rtc中 to `external_IP`.
```

会议 RPC 进程监听 `signalListen`，默认公开端口为 17880。Compose 仅将原始 LiveKit 信令和 RoomService 发布到本机回环 17883，后端通过 `innerURL` 使用该端口。客户端网络须无法访问原始信令端口，反代也只转发到网关。媒体 TCP/UDP 端口继续按原配置开放。OpenMeeting 签发和 SFU 续签使用同一 LiveKit 密钥，各网关使用同一持久化 Redis，并防止准入键被淘汰。切换时全部公开信令路由应一并切到网关。旧版无准入代号的票据需向 OpenMeeting 重新申领。准入记录的有效期为 30 天。使用 Docker Engine 28 或更新版本，或以容器网络防火墙落实同等隔离。部署后从客户端网络验证原始信令端口不可达。


#### 4. 配置私有 JWT 签名密钥
`config/openmeeting-api.yml`、`config/openmeeting-rpc-user.yml` 与 `config/openmeeting-admin-api.yml` 中的默认示例密钥已清空为 `""`。本地启动或部署前，必须注入**不少于 32 字节**的随机私有签名密钥（例如使用 `openssl rand -hex 32` 生成），否则服务将在启动校验阶段拒绝启动：

- `config/openmeeting-api.yml`（`token.secret` 或 `secret`）与 `config/openmeeting-rpc-user.yml`（`token.secret`）：两者需配置**一致**的签名密钥，以确保用户 RPC 签发的 Access Token 能在 API 网关正常验签；密钥轮换期间可同步配置 `token.previousSecrets` 平滑过渡。
- `config/openmeeting-admin-api.yml`（`secret`）：用于管理台管理员令牌签发与校验，建议独立设置，勿与普通用户密钥混用。

请勿将生产环境私有密钥提交至版本库。

#### 5. 初始化
第一次编译前，linux/mac平台下执行：
```bash
bash bootstrap.sh
```

windows执行
```bash
bootstrap.bat
```

#### 6. 编译以及运行
```bash
mage && mage start
```



+ **[Docker 部署指南]()**


### 如何增加会议的用户
+ 把请求地址替换为你的IP或者域名，端口号默认为11022，把用户的账号信息填写下。
```bash
curl -X POST "替换成你的IP或域名:11022/admin/user/register" \
-H "Content-Type: application/json" \
-H "operationID: 123456789" \
-d '{
  "password": "your_password",
  "account": "your_account",
  "nickname": "your_nickname"
}'
```

+ 然后可以用这个账号的account和password登陆到客户端了。


## 系统支持

支持 Linux、Windows、Mac 系统以及 ARM 和 AMD CPU 架构。

## :link: 相关链接

+ **[开发手册]()**
+ **[更新日志]()**

## :writing_hand: 如何贡献

我们欢迎任何形式的贡献！在提交 Pull Request 之前，请确保阅读我们的[贡献者文档](https://github.com/openimsdk/open-im-server/blob/main/CONTRIBUTING.md)

+ **[报告 Bug](https://github.com/openimsdk/openmeeting-server/issues/new?assignees=&labels=kind%2Fbug&projects=&template=bug-report.yaml&title=%5BBUG%5D+)**
+ **[提出新特性](https://github.com/openimsdk/openmeeting-server/issues/new?assignees=&labels=feature+request&projects=&template=feature-request.yaml&title=%5BFEATURE+REQUEST%5D+)**
+ **[提交 Pull Request](https://github.com/openimsdk/openmeeting-server/pulls)**

感谢您的贡献，一起来打造强大的即时音视频会议系统！

## :closed_book: 许可证

OpenMeeting 在 GNU AFFERO GENERAL PUBLIC LICENSE 3.0 许可下可用。查看[LICENSE 文件](https://github.com/openimsdk/openmeeting-server/blob/main/LICENSE)了解更多信息。

## 🔮 Thanks to our contributors!

<a href="https://github.com/openimsdk/openmeeting-server/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=openimsdk/openmeeting-server" />
</a>
