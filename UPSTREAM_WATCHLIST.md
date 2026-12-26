# bililive-go 上游同步与延后特性关注清单（UPSTREAM_WATCHLIST）

> **维护分支**：`fix/kuaishou-playlist-path`  
> **个人 Fork 远端**：`fork` → `https://github.com/professorczh/bililive-go.git`  
> **官方上游远端**：`origin` → `https://github.com/bililive-go/bililive-go.git`  
> **上次评估快照**：`origin/master` 截至 `04be293`（2026-12-26）  
> **同步原则**：**严禁整支 `merge` 或 `rebase` 上游 `origin/master`**；始终采用 `git cherry-pick -x` 或定向适配，完整保留本地定制能力（快手标题/流地址修复、微博监控与 `auto_replay`、B站/抖音付费 DRM 识别、`match_mode`、`notify_only`、仅音频模式、12h 会话延续、`/api/lives/{id}/stream`）。

---

## 一、本次已吸收 / 适配的上游提交（2026-12-26）

| 上游 SHA | 标题 | 引入方式 | 状态与说明 |
| :--- | :--- | :--- | :--- |
| `2036174` | `fix(recorders): getParser 在 parserLock 未初始化时做空指针防御` | `cherry-pick -x`（本地 `ece5f54`） | 已合入 `src/recorders/recorder.go` |
| `d27082f` | `fix(recorders): CloseForRestart 保持完整等待 run 退出，不受 CloseAndWait 超时截断` | 跳过（已有等效逻辑） | 我们分支未引入 `CloseAndWait` 超时截断，`CloseForRestart` 原本就是 `r.Close(); <-r.done` |
| `5edfd86` | `feat: 为 ffmpeg http 输入增加可选的 -reconnect 重连参数 (#1243)` | `cherry-pick -x`（本地 `96008fb`） | 已合入，新增 `feature.ffmpeg_reconnect`（**默认关闭**，按需在 `config.yml` 开启） |
| `5e44ebd` | `fix(bilibili): 主播信息接口携带 Cookie 并在 412 时保留开播状态` | 定向适配 `src/live/bilibili/bilibili.go` | 保留 `getRoomBaseInfo` 优先、`ApiPaidLive`/`DrmEncrypted`/`PlatformStartTime` 与 `l.Options`；吸收 Chrome 140 UA、10 分钟主播名缓存 + 开播瞬间刷新、412 如实报错且已有缓存时沿用旧主播名 |
| `3ac4226` | `fix(bilibili): 主播接口返回空主播名时视为获取失败` | 定向适配 `src/live/bilibili/bilibili.go` | 空主播名返回错误（首次无缓存时不再用 `data.description` 兜底） |
| `0337bfa` | `fix(bilibili): 房间接口缺少有效 live_status 时报错` | 定向适配 `src/live/bilibili/bilibili.go` | 校验 `data.live_status` 存在且为数字，防止异常响应误判为未开播 |
| `71e0eaf` | `fix(bilibili): fallback HEVC 分支被过滤时继续回退尝试 AVC FLV` | 定向适配 `src/live/bilibili/bilibili.go` | fallback 先试 HEVC M3U8，无有效 URL 时继续回退 AVC FLV |

---

## 二、短期暂不使用、后期可关注回引的上游特性

### 1. Tier-2：并发竞态与配置热更新
- **`0724267`** — `fix(live): 消除 bilibili/twitch/douyu 房间身份字段并发读写竞态`
  - **暂缓原因**：涉及 `base_live.go` 等 7 个文件，当前无明显并发崩溃。
  - **触发时机**：若后续运行日志出现并发读写竞态（race）或相关 panic，再单独评估回引。
- **`0aa382f`** — `fix(config): 修复房间选项热更新并发问题`
  - **暂缓原因**：涉及 `handler.go`、`base_live.go`、`kuaishou.go` 等 15 个文件，会引入 `l.GetOptions()` 接口迁移，改动面较大。
  - **触发时机**：若未来频繁在录制中通过 WebUI/API 热改房间配置并遇到竞态，再评估整体迁移到 `GetOptions()`。

### 2. 抖音真源流选择与清晰度策略
- **`8c1756f` / `7462126` / `4db9cec`** — 抖音真源流选择与相关解析升级
  - **暂缓原因**：耦合新版 `biliLive-tools` 与 20+ 文件改动（含 `webapp`），短期内现有抖音监听/录制稳定。
  - **触发时机**：当抖音接口变动导致现有真源流缺失、清晰度异常或 `bililive-tools` 无法正常解析时，再整体规划升级。

### 3. FLV 代理无缝重连与编码变更分段
- **`ef22fc5`** — `enable_flv_proxy_segment`（1,400+ 行 FLV 代理重连 + SPS/PPS 变更自动分段）
  - **暂缓原因**：改动体量大，且当前 `1.254` 以仅音频录制为主，正式比赛视频录制走 `1.6` 的 `match_recorder.py`。
  - **触发时机**：如果未来在 `1.254` 上大规模开启视频录制并遇到中途编码参数变更花屏/断流，再评估引入。

### 4. 已合入但暂未开启的可选开关
- **`feature.ffmpeg_reconnect`**（来自 `5edfd86`）
  - **当前状态**：代码已合入，默认 `false` 关闭。
  - **触发时机**：若网络波动（如 Wi-Fi/宽带闪断）导致同一场直播被 FFmpeg 切成多段碎文件，可在 `config.yml` 或房间覆盖配置中打开 `feature.ffmpeg_reconnect: true`。

### 5. 当前无需求、可忽略项
- 上游 `webapp` 常规升级（本地已有深色模式与定制状态字段）
- 虎牙弹幕 / 自定义 M3U8 录制 / Windows 路径防护 / Sentry 监控

---

## 三、自研待办与后期规划关注项

1. **快手实时弹幕接入（✅ 已于 2026-12-26 完成上线）**
   - 实现：`src/recorders/danmaku/kuaishou/` + `src/recorders/danmaku/kuaishou_recorder.go`，已接入 `src/recorders/recorder.go`（`.ass` 录制）与 `src/servers/danmaku_stream.go`（`/api/lives/{id}/danmaku/stream` SSE 实时弹幕）。
   - 协议要点：`/live_api/liveroom/websocketinfo?caver=2&liveStreamId=...` 需携带 Cookie 与 `kww`（取自 `kwfv1`），切勿在无 `kww` 时单独发送 `Origin`（否则返回 `result: 2`）。
2. **微博监控与 Cookie 维护**
   - 上游无任何微博相关提交，完全由本地自研（`src/live/weibo/` + `tools/weibo_watcher/weibo_watcher.py`）维护。
3. **跨平台 `match_recorder.py` 防重录与 `1.254` 联动**
   - 已于 2026-12-26 在 `1.6` 的 `match_recorder.py` 增加 `_is_bililive_recording` 互斥保护与 `_starting` 并发去重，并修复 `proc.stdin.write("q\n")` 文本管道 bug。
4. **抖音小黄车 / 商品弹出链接监控**
   - 现状：技术上可通过弹幕同通道 Protobuf 电商事件（实时讲解卡/上下架）+ 橱窗列表 HTTP 接口（全量商品与链接）实现；当前无在播带货场次。
   - 触发时机：下次董路/团队抖音开播挂小黄车时实流抓包验证消息帧与签名字段。
