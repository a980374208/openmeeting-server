# OpenMeeting Server Source Code Deployment Guide

### 1. Downloading the Source Code

```bash
git clone https://github.com/openimsdk/openmeeting-server.git && cd openmeeting-server
```


### 2. Deploying Related Dependencies Component (Etcd, MongoDB, Redis, LiveKit)
```bash
# install dependencies component
docker compose up -d

# Checking if Related Dependencies components are Running Properly
docker ps
```

#### LiveKit SFU version

Compose reads `LIVEKIT_IMAGE` from the repository root `.env`. The tested Linux/amd64 image is LiveKit Server 1.13.11, pinned to `livekit/livekit-server@sha256:25cd902de7cacbd5f1f779f6a6ac1eae20ba8f56b0935934ce6b0ab80d1e3d20`. Run `docker compose config --images` and check the resolved digest before deploying. The Helm charts in this repository deploy application services only. For an external SFU, pin the same digest in the release that manages LiveKit and check the rendered workload image.

Before upgrading, record the running digest and test the candidate by digest in staging. Record the server version and the protocol version negotiated by each supported client. Verify join, publish, subscribe, reconnect, mute, unmute requests and camera control. Promote that exact digest only after these checks pass. Check the running image and version after rollout. Restore the recorded digest if any check fails.

### 3. Set external IP
```bash
Modify the `url` in `config/live.yml` to `ws://external_IP:17880` or a domain name.
```

### 4. Initialization
Before the first compilation, execute on Linux/Mac platforms:
```bash
bash bootstrap.sh
```
On Windows execute:
```bash
bootstrap.bat
```

### 5. compile and run
```bash
mage && mage start
```






