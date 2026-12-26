package danmaku

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"errors"

	"github.com/sirupsen/logrus"

	"github.com/bililive-go/bililive-go/src/configs"
	"github.com/bililive-go/bililive-go/src/recorders/danmaku/douyin"
)

// HeatMetricBucket 热度指标切片（5秒采样周期）
type HeatMetricBucket struct {
	TimeSec    int64 `json:"time_sec"`
	Danmaku    int64 `json:"danmaku"`
	Likes      int64 `json:"likes"`
	TotalLikes int64 `json:"total_likes"`
}

// TalkSegment records one speaking interval (seconds relative to segment start).
type TalkSegment struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

// GuestRecord stores full profile + presence + speaking timeline for one participant.
type GuestRecord struct {
	douyin.LinkMicParticipant
	FirstSeenAt  string        `json:"first_seen_at"`
	LastSeenAt   string        `json:"last_seen_at"`
	FirstSeenSec float64       `json:"first_seen_sec"`
	LastSeenSec  float64       `json:"last_seen_sec"`
	TalkSegments []TalkSegment `json:"talk_segments,omitempty"`
}

// GuestsSidecar is written as <stem>_guests.json alongside .ass and _heat.json.
type GuestsSidecar struct {
	RoomID         string        `json:"room_id"`
	SegmentStartAt string        `json:"segment_start_at"`
	SegmentEndAt   string        `json:"segment_end_at"`
	Scene          string        `json:"scene,omitempty"`
	UILayout       int           `json:"ui_layout,omitempty"`
	Host           *GuestRecord  `json:"host,omitempty"`
	Guests         []GuestRecord `json:"guests"`
}

type talkOpenState struct {
	talking  bool
	startSec float64
}

// DouyinDanmakuRecorder 抖音弹幕录制器
type DouyinDanmakuRecorder struct {
	baseRecorder
	roomID      string
	cookies     string
	client      *douyin.DouyinClient
	heatMu      sync.Mutex
	heatBuckets map[int64]*HeatMetricBucket

	guestMu    sync.Mutex
	realRoomID uint64
	scene      string
	uiLayout   int
	hostRec    *GuestRecord
	guestMap   map[string]*GuestRecord
	talkState  map[string]*talkOpenState

	ecomTracker   *douyin.EcomTracker
	ecomCancel    context.CancelFunc
	ecomRefreshCh chan struct{}
}

// NewDouyinDanmakuRecorder 创建抖音弹幕录制器
func NewDouyinDanmakuRecorder(roomID, cookies, outputFile string, cfg configs.DanmakuConfig, logger *logrus.Entry) *DouyinDanmakuRecorder {
	return &DouyinDanmakuRecorder{
		baseRecorder: baseRecorder{
			outputFile: outputFile,
			cfg:        cfg,
			logger:     logger,
		},
		roomID:      roomID,
		cookies:     cookies,
		heatBuckets: make(map[int64]*HeatMetricBucket),
		guestMap:    make(map[string]*GuestRecord),
		talkState:   make(map[string]*talkOpenState),
	}
}

// Start 开始弹幕录制
func (r *DouyinDanmakuRecorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.running {
		return nil
	}

	r.startAt = time.Now()

	assWriter, err := NewAssWriter(r.outputFile, r.startAt, r.cfg, "Douyin Danmaku")
	if err != nil {
		return err
	}
	r.assWriter = assWriter

	var onGift func(username, giftName string, num int)
	if r.cfg.RecordDouyinGift != nil && *r.cfg.RecordDouyinGift {
		onGift = func(username, giftName string, num int) {
			r.addGift(time.Now(), username, giftName, num, 0, "")
		}
	}
	r.client = douyin.NewDouyinClient(r.roomID, r.cookies, r.onDanmaku, onGift, r.logger)
	r.client.SetOnLike(r.onLike)
	r.client.SetOnRaw(r.onRawMessage)

	if err := r.client.Start(ctx); err != nil {
		assWriter.Close()
		return err
	}

	r.ecomTracker = douyin.NewEcomTracker(r.startAt, r.roomID)
	r.ecomRefreshCh = make(chan struct{}, 1)
	ecomCtx, ecomCancel := context.WithCancel(ctx)
	r.ecomCancel = ecomCancel
	go r.runEcomMonitor(ecomCtx)

	r.running = true
	r.logger.Info("抖音弹幕录制已启动（监听弹幕、点赞、连麦嘉宾与小黄车电商数据）")

	return nil
}

// Stop 停止弹幕录制
func (r *DouyinDanmakuRecorder) Stop() {
	w := r.stopBase()
	if r.ecomCancel != nil {
		r.ecomCancel()
		r.ecomCancel = nil
	}
	c := r.client
	r.client = nil
	if c != nil {
		c.Stop()
	}
	if w != nil {
		w.Close()
	}
	r.saveHeatFile()
	r.saveGuestsFile()
	r.saveEcomFile()
	r.logger.Infof("抖音弹幕录制已停止，共录制 %d 条弹幕", r.GetCount())
}

// onRawMessage parses LinkMic sync snapshots, SEI speaking states, and e-commerce pushes.
func (r *DouyinDanmakuRecorder) onRawMessage(method string, payload []byte) {
	if r.ecomTracker != nil && douyin.IsEcomWSSMethod(method) {
		if r.ecomTracker.RecordWSSEvent(time.Now(), method, payload) && r.ecomRefreshCh != nil {
			select {
			case r.ecomRefreshCh <- struct{}{}:
			default:
			}
		}
	}
	switch method {
	case "WebcastRoomDataSyncMessage":
		snap := douyin.ParseRoomLinkMicSync(payload)
		if snap != nil {
			r.recordLinkMicSnapshot(time.Now(), snap)
		}
	case "WebcastBackupSEIMessage":
		sei := douyin.ParseBackupSEIGrids(payload)
		if sei != nil {
			r.recordSEIGrids(time.Now(), sei)
		}
	}
}

func (r *DouyinDanmakuRecorder) runEcomMonitor(ctx context.Context) {
	var meta *douyin.EcomRoomMeta
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.Err() != nil {
			return
		}
		m, err := douyin.FetchEcomRoomMeta(ctx, r.roomID, r.cookies)
		if err == nil && m != nil {
			meta = m
			r.ecomTracker.SetRoomMeta(meta)
			break
		}
		if err != nil {
			r.logger.WithError(err).Debugf("获取抖音小黄车房间元数据失败 (第 %d/3 次)", attempt)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt*3) * time.Second):
		}
	}
	if meta == nil {
		return
	}
	if strings.TrimSpace(r.cookies) == "" {
		r.logger.Debug("未配置抖音 Cookie，仅监听小黄车 WSS 电商事件")
		return
	}

	const (
		pollInterval = 60 * time.Second
		minCooldown  = 5 * time.Second
	)
	var lastFetch time.Time
	doPoll := func() bool {
		if ctx.Err() != nil {
			return false
		}
		lastFetch = time.Now()
		snap, err := douyin.FetchEcomPromotions(ctx, meta, r.roomID, r.cookies)
		if err != nil {
			if errors.Is(err, douyin.ErrEcomAuthRequired) {
				r.logger.WithError(err).Warn("抖音小黄车接口需要登录 Cookie，已停止 HTTP 轮询（保留 WSS 电商事件监听）")
				return false
			}
			r.logger.WithError(err).Debug("轮询抖音小黄车商品失败")
			return true
		}
		r.ecomTracker.ApplySnapshot(snap.FetchedAt, snap)
		return true
	}

	// Poll immediately, then keep polling every 60s even when cart is initially closed
	// so repeated mid-stream cart open/close cycles are captured.
	if !doPoll() {
		return
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !doPoll() {
				return
			}
		case <-r.ecomRefreshCh:
			wait := minCooldown - time.Since(lastFetch)
			if wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			if !doPoll() {
				return
			}
		}
	}
}

func (r *DouyinDanmakuRecorder) saveEcomFile() {
	if r.ecomTracker == nil {
		return
	}
	sidecar := r.ecomTracker.BuildSidecar(time.Now())
	if sidecar == nil {
		return
	}
	outPath := strings.TrimSuffix(r.outputFile, filepath.Ext(r.outputFile)) + "_ecom.json"
	data, err := json.MarshalIndent(sidecar, "", "  ")
	if err != nil {
		r.logger.WithError(err).Warn("序列化 _ecom.json 失败")
		return
	}
	if err := os.WriteFile(outPath, data, 0644); err != nil {
		r.logger.WithError(err).Warnf("保存小黄车电商数据失败: %s", outPath)
		return
	}
	r.logger.Infof("已保存小黄车电商数据: %s (商品 %d 件, 开车 %d 次, 关车 %d 次, 购买提示 %d 次)",
		outPath, len(sidecar.Products), sidecar.CartOpenCount, sidecar.CartCloseCount, sidecar.BuyNoticeCount)
}

func (r *DouyinDanmakuRecorder) recordLinkMicSnapshot(now time.Time, snap *douyin.LinkMicSyncSnapshot) {
	if r.startAt.IsZero() {
		return
	}
	relSec := round1(now.Sub(r.startAt).Seconds())
	if relSec < 0 {
		relSec = 0
	}
	tsStr := now.Format(time.RFC3339)

	r.guestMu.Lock()
	defer r.guestMu.Unlock()

	if snap.RoomID != 0 {
		r.realRoomID = snap.RoomID
	}
	if snap.Scene != "" {
		r.scene = snap.Scene
	}

	for _, p := range snap.Participants {
		if p.Role == "host" {
			if r.hostRec == nil {
				r.hostRec = &GuestRecord{
					LinkMicParticipant: p,
					FirstSeenAt:        tsStr,
					LastSeenAt:         tsStr,
					FirstSeenSec:       relSec,
					LastSeenSec:        relSec,
				}
			} else {
				prevTalk := r.hostRec.TalkSegments
				prevFirstAt, prevFirstSec := r.hostRec.FirstSeenAt, r.hostRec.FirstSeenSec
				r.hostRec.LinkMicParticipant = p
				r.hostRec.FirstSeenAt = prevFirstAt
				r.hostRec.FirstSeenSec = prevFirstSec
				r.hostRec.LastSeenAt = tsStr
				r.hostRec.LastSeenSec = relSec
				r.hostRec.TalkSegments = prevTalk
			}
			continue
		}

		key := guestKey(p)
		existing, ok := r.guestMap[key]
		if !ok {
			r.guestMap[key] = &GuestRecord{
				LinkMicParticipant: p,
				FirstSeenAt:        tsStr,
				LastSeenAt:         tsStr,
				FirstSeenSec:       relSec,
				LastSeenSec:        relSec,
			}
			r.logger.Infof("检测到连麦嘉宾: %s (display_id=%s, user_id=%d, platform=%s)", p.Nickname, p.DisplayID, p.UserID, p.DevicePlatform)
		} else {
			prevTalk := existing.TalkSegments
			prevFirstAt, prevFirstSec := existing.FirstSeenAt, existing.FirstSeenSec
			existing.LinkMicParticipant = p
			existing.FirstSeenAt = prevFirstAt
			existing.FirstSeenSec = prevFirstSec
			existing.LastSeenAt = tsStr
			existing.LastSeenSec = relSec
			existing.TalkSegments = prevTalk
		}
	}
}

func guestKey(p douyin.LinkMicParticipant) string {
	if p.UserID != 0 {
		return fmt.Sprintf("u:%d", p.UserID)
	}
	if p.SecUID != "" {
		return "s:" + p.SecUID
	}
	if p.LinkMicIDStr != "" {
		return "l:" + p.LinkMicIDStr
	}
	return "n:" + p.Nickname
}

func (r *DouyinDanmakuRecorder) recordSEIGrids(now time.Time, sei *douyin.SEIGridSnapshot) {
	if r.startAt.IsZero() {
		return
	}
	relSec := round1(now.Sub(r.startAt).Seconds())
	if relSec < 0 {
		relSec = 0
	}

	r.guestMu.Lock()
	defer r.guestMu.Unlock()

	if sei.UILayout != 0 {
		r.uiLayout = sei.UILayout
	}

	activeUIDs := make(map[string]bool, len(sei.Grids))
	for _, g := range sei.Grids {
		if g.UidStr == "" {
			continue
		}
		activeUIDs[g.UidStr] = true
		st, ok := r.talkState[g.UidStr]
		if !ok {
			st = &talkOpenState{}
			r.talkState[g.UidStr] = st
		}
		isTalking := g.Talk > 0
		if isTalking && !st.talking {
			st.talking = true
			st.startSec = relSec
		} else if !isTalking && st.talking {
			st.talking = false
			r.appendTalkSegmentLocked(g.UidStr, st.startSec, relSec)
		}
	}

	// Close any talk segment whose participant left the SEI grid
	for uid, st := range r.talkState {
		if st.talking && !activeUIDs[uid] {
			st.talking = false
			r.appendTalkSegmentLocked(uid, st.startSec, relSec)
		}
	}
}

func (r *DouyinDanmakuRecorder) appendTalkSegmentLocked(uidStr string, startSec, endSec float64) {
	if endSec <= startSec {
		return
	}
	seg := TalkSegment{StartSec: round1(startSec), EndSec: round1(endSec)}
	if r.hostRec != nil && r.hostRec.LinkMicIDStr == uidStr {
		r.hostRec.TalkSegments = append(r.hostRec.TalkSegments, seg)
		return
	}
	for _, g := range r.guestMap {
		if g.LinkMicIDStr == uidStr {
			g.TalkSegments = append(g.TalkSegments, seg)
			return
		}
	}
}

func (r *DouyinDanmakuRecorder) saveGuestsFile() {
	now := time.Now()
	endSec := round1(now.Sub(r.startAt).Seconds())
	if endSec < 0 {
		endSec = 0
	}

	r.guestMu.Lock()
	defer r.guestMu.Unlock()

	if r.hostRec == nil && len(r.guestMap) == 0 {
		return
	}

	// Flush any still-open talk segments
	for uid, st := range r.talkState {
		if st.talking {
			st.talking = false
			r.appendTalkSegmentLocked(uid, st.startSec, endSec)
		}
	}

	guests := make([]GuestRecord, 0, len(r.guestMap))
	for _, g := range r.guestMap {
		guests = append(guests, *g)
	}
	sort.Slice(guests, func(i, j int) bool {
		return guests[i].FirstSeenSec < guests[j].FirstSeenSec
	})

	roomStr := r.roomID
	if r.realRoomID != 0 {
		roomStr = fmt.Sprintf("%d", r.realRoomID)
	}
	sidecar := GuestsSidecar{
		RoomID:         roomStr,
		SegmentStartAt: r.startAt.Format(time.RFC3339),
		SegmentEndAt:   now.Format(time.RFC3339),
		Scene:          r.scene,
		UILayout:       r.uiLayout,
		Host:           r.hostRec,
		Guests:         guests,
	}

	outPath := strings.TrimSuffix(r.outputFile, filepath.Ext(r.outputFile)) + "_guests.json"
	data, err := json.MarshalIndent(sidecar, "", "  ")
	if err != nil {
		r.logger.WithError(err).Warn("序列化 _guests.json 失败")
		return
	}
	if err := os.WriteFile(outPath, data, 0644); err != nil {
		r.logger.WithError(err).Warnf("保存连麦嘉宾数据失败: %s", outPath)
		return
	}
	r.logger.Infof("已保存连麦嘉宾数据: %s (嘉宾 %d 位)", outPath, len(guests))
}

func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

// onDanmaku 弹幕回调
func (r *DouyinDanmakuRecorder) onDanmaku(username, content string) {
	r.addDanmaku(time.Now(), username, content, 16777215)
	r.recordDanmakuMetric()
}

// onLike 点赞回调
func (r *DouyinDanmakuRecorder) onLike(username string, count int64, total int64) {
	r.recordLikeMetric(count, total)
}

func (r *DouyinDanmakuRecorder) recordDanmakuMetric() {
	if r.startAt.IsZero() {
		return
	}
	sec := int64(time.Since(r.startAt).Seconds())
	bucketSec := (sec / 5) * 5
	r.heatMu.Lock()
	defer r.heatMu.Unlock()
	b, ok := r.heatBuckets[bucketSec]
	if !ok {
		b = &HeatMetricBucket{TimeSec: bucketSec}
		r.heatBuckets[bucketSec] = b
	}
	b.Danmaku++
}

func (r *DouyinDanmakuRecorder) recordLikeMetric(count int64, total int64) {
	if r.startAt.IsZero() {
		return
	}
	sec := int64(time.Since(r.startAt).Seconds())
	bucketSec := (sec / 5) * 5
	r.heatMu.Lock()
	defer r.heatMu.Unlock()
	b, ok := r.heatBuckets[bucketSec]
	if !ok {
		b = &HeatMetricBucket{TimeSec: bucketSec}
		r.heatBuckets[bucketSec] = b
	}
	b.Likes += count
	b.TotalLikes = total
}

func (r *DouyinDanmakuRecorder) saveHeatFile() {
	r.heatMu.Lock()
	defer r.heatMu.Unlock()

	if len(r.heatBuckets) == 0 {
		return
	}

	var list []*HeatMetricBucket
	for _, b := range r.heatBuckets {
		list = append(list, b)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].TimeSec < list[j].TimeSec
	})

	heatPath := strings.TrimSuffix(r.outputFile, filepath.Ext(r.outputFile)) + "_heat.json"
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		r.logger.WithError(err).Warn("序列化 _heat.json 失败")
		return
	}

	if err := os.WriteFile(heatPath, data, 0644); err != nil {
		r.logger.WithError(err).Warnf("保存热度数据失败: %s", heatPath)
		return
	}
	r.logger.Infof("已保存热度指标数据: %s (%d 个时间采样桶)", heatPath, len(list))
}
