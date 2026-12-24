package live

import (
	"encoding/json"
	"time"

	"github.com/bililive-go/bililive-go/src/types"
)

// AvailableStreamInfo 可用流信息（用于API展示）
type AvailableStreamInfo struct {
	Format      string  `json:"format"`                 // 格式: flv, hls, rtmp
	Quality     string  `json:"quality"`                // 清晰度标识: 1080p, 720p, 原画
	QualityName string  `json:"quality_name,omitempty"` // 清晰度汉字名称: 蓝光, 超清, 高清
	Description string  `json:"description,omitempty"`  // 平台提供的清晰度名称
	Width       int     `json:"width,omitempty"`        // 宽度
	Height      int     `json:"height,omitempty"`       // 高度
	Bitrate     int     `json:"bitrate,omitempty"`      // 码率 (kbps)
	FrameRate   float64 `json:"frame_rate,omitempty"`   // 帧率
	Codec       string  `json:"codec,omitempty"`        // 视频编码: h264, h265
	AudioCodec  string  `json:"audio_codec,omitempty"`  // 音频编码

	// 用于前端流选择的属性组合
	AttributesForStreamSelect map[string]string `json:"attributes_for_stream_select,omitempty"`
}

// QualityNameMap 分辨率到汉字名称的映射
var QualityNameMap = map[string]string{
	"原画":       "原画",
	"蓝光":       "蓝光",
	"超清":       "超清",
	"高清":       "高清",
	"流畅":       "流畅",
	"4K":       "4K",
	"1080p":    "蓝光",
	"1080":     "蓝光",
	"720p":     "超清",
	"720":      "超清",
	"480p":     "高清",
	"480":      "高清",
	"360p":     "流畅",
	"360":      "流畅",
	"original": "原画",
	"OD":       "原画",
}

// GetQualityName 获取清晰度的汉字名称
func GetQualityName(quality string) string {
	if name, ok := QualityNameMap[quality]; ok {
		return name
	}
	return quality
}

type Info struct {
	Live                 Live
	HostName, RoomName   string
	Status               bool // means isLiving, maybe better to rename it
	Listening, Recording bool
	RecordingPreparing   bool // 有 recorder 但尚未真正开始录制（重试中）
	Initializing         bool
	CustomLiveId         string
	AudioOnly            bool
	NotifyOnly           bool   // 仅开播提醒模式
	MatchMode            bool   // 比赛模式（完整录播）
	AutoReplay           bool   // 下播后自动拉取回放母带
	PaidLive             bool   // 付费/会员加密流（仅录弹幕）
	ApiPaidLive          bool   // 平台 API 直接上报的付费场次（与 recorder 加密探针隔离，防共享缓存串状态）
	DrmEncrypted         bool   // 平台明确返回 DRM 加密（无法后端拉流）
	PlatformStartTime    int64  // 平台官方开播 Unix 秒（0 表示平台未提供）
	ActiveLiveUrl        string // 动态直播间 URL（如微博主页模式解析出的当场直播链接）
	EndedLiveID          string // 刚结束场次的动态 live_id（不序列化，用于下播自动触发回放母带）
	EndedReplayUrl       string // 刚结束场次的回放 m3u8 地址（不序列化）
	EndedStartTime       int64  // 刚结束场次的官方开播 Unix 秒（不序列化）
	// 最近一次 API 请求的错误信息（用于前端显示错误提示）
	LastError string
	// 可用流列表（最近一次获取的）
	AvailableStreams []*AvailableStreamInfo
	// 可用流更新时间
	AvailableStreamsUpdatedAt int64
}

type InfoCookie struct {
	Platform_cn_name string
	Host             string
	Cookie           string
}

func (i *Info) MarshalJSON() ([]byte, error) {
	t := struct {
		Id                        types.LiveID           `json:"id"`
		LiveUrl                   string                 `json:"live_url"`
		PlatformCNName            string                 `json:"platform_cn_name"`
		HostName                  string                 `json:"host_name"`
		RoomName                  string                 `json:"room_name"`
		Status                    bool                   `json:"status"`
		Listening                 bool                   `json:"listening"`
		Recording                 bool                   `json:"recording"`
		RecordingPreparing        bool                   `json:"recording_preparing,omitempty"`
		Initializing              bool                   `json:"initializing"`
		LastStartTime             string                 `json:"last_start_time,omitempty"`
		LastStartTimeUnix         int64                  `json:"last_start_time_unix,omitempty"`
		LastEndTime               string                 `json:"last_end_time,omitempty"`
		LastEndTimeUnix           int64                  `json:"last_end_time_unix,omitempty"`
		RecentSessions            []SessionRecord        `json:"recent_sessions,omitempty"`
		AudioOnly                 bool                   `json:"audio_only"`
		NotifyOnly                bool                   `json:"notify_only"`
		MatchMode                 bool                   `json:"match_mode,omitempty"`
		AutoReplay                bool                   `json:"auto_replay,omitempty"`
		PaidLive                  bool                   `json:"paid_live,omitempty"`
		DrmEncrypted              bool                   `json:"drm_encrypted,omitempty"`
		ActiveLiveUrl             string                 `json:"active_live_url,omitempty"`
		NickName                  string                 `json:"nick_name"`
		LastError                 string                 `json:"last_error,omitempty"`
		AvailableStreams          []*AvailableStreamInfo `json:"available_streams,omitempty"`
		AvailableStreamsUpdatedAt int64                  `json:"available_streams_updated_at,omitempty"`
	}{
		Id:                        i.Live.GetLiveId(),
		LiveUrl:                   i.Live.GetRawUrl(),
		PlatformCNName:            i.Live.GetPlatformCNName(),
		HostName:                  i.HostName,
		RoomName:                  i.RoomName,
		Status:                    i.Status,
		Listening:                 i.Listening,
		Recording:                 i.Recording,
		RecordingPreparing:        i.RecordingPreparing,
		Initializing:              i.Initializing,
		AudioOnly:                 i.AudioOnly,
		NotifyOnly:                i.NotifyOnly,
		MatchMode:                 i.MatchMode,
		AutoReplay:                i.AutoReplay,
		PaidLive:                  i.PaidLive,
		DrmEncrypted:              i.DrmEncrypted,
		ActiveLiveUrl:             i.ActiveLiveUrl,
		NickName:                  i.Live.GetOptions().NickName,
		LastError:                 i.LastError,
		AvailableStreams:          i.AvailableStreams,
		AvailableStreamsUpdatedAt: i.AvailableStreamsUpdatedAt,
	}
	// Prefer platform-reported start timestamp when live and within a sane window (<=48h ago, <=5m ahead)
	if i.Status && i.PlatformStartTime > 0 {
		nowSec := time.Now().Unix()
		if i.PlatformStartTime <= nowSec+300 && nowSec-i.PlatformStartTime <= 48*3600 {
			pt := time.Unix(i.PlatformStartTime, 0)
			t.LastStartTime = pt.Format("2006-01-02 15:04:05")
			t.LastStartTimeUnix = i.PlatformStartTime
		}
	}
	if t.LastStartTimeUnix == 0 && !i.Live.GetLastStartTime().IsZero() {
		t.LastStartTime = i.Live.GetLastStartTime().Format("2006-01-02 15:04:05")
		t.LastStartTimeUnix = i.Live.GetLastStartTime().Unix()
	}
	if endT := GetLastEndTime(string(i.Live.GetLiveId())); !endT.IsZero() {
		t.LastEndTime = endT.Format("2006-01-02 15:04:05")
		t.LastEndTimeUnix = endT.Unix()
	}
	if hist := GetRecentSessions(string(i.Live.GetLiveId()), 10); len(hist) > 0 {
		t.RecentSessions = hist
	}
	return json.Marshal(t)
}
