# bililive-go 正确源码路径、编译命令与复盘（2026-12-23）

## 1. 两个重要目录（切勿混淆！）
- **正确源码路径（本机内置 SSD，含全部 12 月补丁）**：
  `/Users/maphi-macminim4/DEV/00_Tools/07_bililive-go/bililive-go`
- **旧备份路径（外置盘，10 月版本，严禁用于编译上线！）**：
  `/Volumes/CG-Maphi/DEV/00_Tools/07_bililive-go/bililive-go`

## 2. 必须携带 `-tags release` 编译
- 若不加 `-tags release`，`src/tools/default_config.go` 会尝试读取磁盘上的 `src/tools/remote-tools-config.json`，导致容器内报错：
  `Failed to initialize RemoteTools: failed to get config data`
  从而使 `bililive-tools`（`127.0.0.1:18110`）无法启动，抖音监听与录制全部暂停。
- **标准交叉编译命令**：
  ```bash
  cd /Users/maphi-macminim4/DEV/00_Tools/07_bililive-go/bililive-go
  NOW=$(date -u +%Y-%m-%d_%H:%M:%S)
  GH=$(git rev-parse --short HEAD 2>/dev/null || echo "local")
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
    -tags release \
    -ldflags "-X github.com/bililive-go/bililive-go/src/consts.BuildTime=${NOW} -X github.com/bililive-go/bililive-go/src/consts.AppVersion=v0.8.3-17-g20881b6 -X github.com/bililive-go/bililive-go/src/consts.GitHash=${GH}" \
    -o /tmp/bililive-go-release-arm64 ./src/cmd/bililive
  ```

## 3. 本次新增 / 验证的改动
- `src/servers/server.go` & `src/servers/handler.go`：新增只读接口 `GET /api/lives/{id}/stream`，返回真实 CDN FLV/HLS 地址与 `referer`（供本机 `mpv` 小窗播放）。
- `src/live/session_history.go` & `src/listeners/listener.go`：12 小时内若存在未下播会话（`end == 0`），容器重启后自动沿用原开播时间，**同时保护 `session_history.json` 和 `last_start_times.json`**。
- 已有 `只录音频模式已启用`（`src/pkg/parser/ffmpeg/ffmpeg.go:244`）与 `recent_sessions` 均已完整保留。

## 4. `1.254` 备份文件（`/mnt/mmcblk2p4/bililive-go/`）
- `bililive-go.good_20261223`：含 `-tags release` + `RemoteTools` + 仅音频 + 12h 会话延续 + `/api/lives/{id}/stream` 的最新实测正常二进制。
- `.appdata/session_history.json.bak_20261223` & `last_start_times.json.bak_20261223`：会话合并前备份。
