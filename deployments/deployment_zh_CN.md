# OpenMeeting Server 源码部署指南

### 1. 下载源码

```bash
git clone https://github.com/openimsdk/openmeeting-server.git && cd openmeeting-server
```


### 2. 部署相关依赖组件(Etcd, MongoDB, Redis, LiveKit)
```bash
# 安装依赖组件
docker compose up -d

# 检查相关依赖组件是否正常运行
docker ps
```

#### LiveKit SFU 版本

Compose 从仓库根目录的 `.env` 读取 `LIVEKIT_IMAGE`。当前验证环境为 Linux/amd64，LiveKit Server 版本为 1.13.11，镜像固定为 `livekit/livekit-server@sha256:25cd902de7cacbd5f1f779f6a6ac1eae20ba8f56b0935934ce6b0ab80d1e3d20`。部署前用 `docker compose config --images` 核对解析后的摘要。本仓 Helm chart 只部署应用服务。使用外置 SFU 时，在管理 LiveKit 的发布配置中固定相同摘要，并检查渲染后的工作负载镜像。

升级前先记录运行中的镜像摘要。在测试环境按摘要部署候选镜像，记录服务端版本和各支持端实际协商的协议号，验证入会、发布、订阅、重连、静音、请求开麦和摄像头控制。全部通过后再发布同一摘要。发布后复核运行镜像和版本，验证失败则回退至原摘要。

### 3. 设置外部IP
```bash
Modify the `url` in `config/live.yml` to `ws://external_IP:17880` or a domain name.
```

### 4. 初始化
第一次编译前，linux/mac平台下执行：
```bash
bash bootstrap.sh
```

windows执行
```bash
bootstrap.bat
```

### 5. 编译以及运行
```bash
mage && mage start
```






