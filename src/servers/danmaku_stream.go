package servers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/sirupsen/logrus"

	"github.com/bililive-go/bililive-go/src/configs"
	"github.com/bililive-go/bililive-go/src/instance"
	"github.com/bililive-go/bililive-go/src/live"
	dmbili "github.com/bililive-go/bililive-go/src/recorders/danmaku/bilibili"
	dmdouyin "github.com/bililive-go/bililive-go/src/recorders/danmaku/douyin"
	dmdouyu "github.com/bililive-go/bililive-go/src/recorders/danmaku/douyu"
	dmkuaishou "github.com/bililive-go/bililive-go/src/recorders/danmaku/kuaishou"
	"github.com/bililive-go/bililive-go/src/types"
)

const (
	danmakuRecentCap       = 30
	danmakuSubscriberBuf   = 128
	danmakuSessionGrace    = 5 * time.Second
	danmakuStreamHeartbeat = 20 * time.Second
)

var errDanmakuPlatformUnsupported = errors.New("danmaku stream platform unsupported")

type danmakuStreamEvent struct {
	Type    string `json:"type"` // "danmaku" | "gift" | "sc" | "guard"
	User    string `json:"user,omitempty"`
	Content string `json:"content"`
	Ts      int64  `json:"ts"`
}

type danmakuRoomSession struct {
	mu          sync.Mutex
	liveID      types.LiveID
	platform    string
	roomID      string
	logger      *logrus.Entry
	subscribers map[chan danmakuStreamEvent]struct{}
	recent      []danmakuStreamEvent
	cancel      context.CancelFunc
	stopClient  func()
	graceTimer  *time.Timer
	closed      bool
}

func (s *danmakuRoomSession) publish(ev danmakuStreamEvent) {
	if ev.Ts == 0 {
		ev.Ts = time.Now().UnixMilli()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.recent = append(s.recent, ev)
	if len(s.recent) > danmakuRecentCap {
		copy(s.recent, s.recent[len(s.recent)-danmakuRecentCap:])
		s.recent = s.recent[:danmakuRecentCap]
	}
	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop for slow subscriber so other subscribers and upstream WS never stall.
		}
	}
	s.mu.Unlock()
}

func (s *danmakuRoomSession) addSubscriber() (chan danmakuStreamEvent, []danmakuStreamEvent) {
	ch := make(chan danmakuStreamEvent, danmakuSubscriberBuf)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		close(ch)
		return ch, nil
	}
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	s.subscribers[ch] = struct{}{}
	replay := make([]danmakuStreamEvent, len(s.recent))
	copy(replay, s.recent)
	return ch, replay
}

func (s *danmakuRoomSession) shutdown() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	cancel := s.cancel
	stopClient := s.stopClient
	for ch := range s.subscribers {
		close(ch)
		delete(s.subscribers, ch)
	}
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if stopClient != nil {
		stopClient()
	}
	s.logger.Info("实时弹幕中继会话已停止")
}

type danmakuRelay struct {
	mu       sync.Mutex
	sessions map[types.LiveID]*danmakuRoomSession
}

var liveDanmakuRelay = &danmakuRelay{
	sessions: make(map[types.LiveID]*danmakuRoomSession),
}

func (r *danmakuRelay) subscribe(liveObj live.Live, platform, roomID string) (*danmakuRoomSession, chan danmakuStreamEvent, []danmakuStreamEvent, error) {
	liveID := liveObj.GetLiveId()

	r.mu.Lock()
	if existing, ok := r.sessions[liveID]; ok {
		existing.mu.Lock()
		closed := existing.closed
		existing.mu.Unlock()
		if !closed {
			ch, replay := existing.addSubscriber()
			r.mu.Unlock()
			return existing, ch, replay, nil
		}
		delete(r.sessions, liveID)
	}
	r.mu.Unlock()

	sess, err := startDanmakuRoomSession(liveObj, platform, roomID)
	if err != nil {
		return nil, nil, nil, err
	}

	r.mu.Lock()
	// Re-check in case another goroutine started a session concurrently.
	if existing, ok := r.sessions[liveID]; ok {
		existing.mu.Lock()
		closed := existing.closed
		existing.mu.Unlock()
		if !closed {
			ch, replay := existing.addSubscriber()
			r.mu.Unlock()
			go sess.shutdown()
			return existing, ch, replay, nil
		}
	}
	r.sessions[liveID] = sess
	ch, replay := sess.addSubscriber()
	r.mu.Unlock()
	return sess, ch, replay, nil
}

func (r *danmakuRelay) unsubscribe(sess *danmakuRoomSession, ch chan danmakuStreamEvent) {
	sess.mu.Lock()
	if _, ok := sess.subscribers[ch]; ok {
		delete(sess.subscribers, ch)
		close(ch)
	}
	if sess.closed || len(sess.subscribers) > 0 {
		sess.mu.Unlock()
		return
	}
	if sess.graceTimer != nil {
		sess.graceTimer.Stop()
	}
	sess.graceTimer = time.AfterFunc(danmakuSessionGrace, func() {
		r.mu.Lock()
		sess.mu.Lock()
		shouldStop := !sess.closed && len(sess.subscribers) == 0
		if shouldStop {
			sess.graceTimer = nil
			if current, ok := r.sessions[sess.liveID]; ok && current == sess {
				delete(r.sessions, sess.liveID)
			}
		}
		sess.mu.Unlock()
		r.mu.Unlock()

		if shouldStop {
			sess.shutdown()
		}
	})
	sess.mu.Unlock()
}

func isDanmakuStreamSupported(platform string) bool {
	switch platform {
	case "抖音", "哔哩哔哩", "斗鱼", "快手":
		return true
	default:
		return false
	}
}

func extractLiveCookies(l live.Live) string {
	u, err := url.Parse(l.GetRawUrl())
	if err != nil {
		return ""
	}
	if opts := l.GetOptions(); opts != nil && opts.Cookies != nil {
		cookies := opts.Cookies.Cookies(u)
		if len(cookies) > 0 {
			parts := make([]string, 0, len(cookies))
			for _, c := range cookies {
				parts = append(parts, c.Name+"="+c.Value)
			}
			return strings.Join(parts, "; ")
		}
	}
	if cfg := configs.GetCurrentConfig(); cfg != nil && cfg.Cookies != nil {
		if ck, ok := cfg.Cookies[u.Host]; ok {
			return ck
		}
	}
	return ""
}

func extractDanmakuRoomID(l live.Live, platform string) string {
	switch platform {
	case "抖音":
		u, err := url.Parse(l.GetRawUrl())
		if err != nil {
			return ""
		}
		paths := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(paths) < 1 {
			return ""
		}
		return paths[0]
	case "哔哩哔哩":
		u, err := url.Parse(l.GetRawUrl())
		if err != nil {
			return ""
		}
		paths := strings.Split(u.Path, "/")
		if len(paths) < 2 {
			return ""
		}
		if _, err := strconv.Atoi(paths[1]); err != nil {
			return ""
		}
		return paths[1]
	case "斗鱼":
		type roomIDProvider interface {
			GetRoomID() string
		}
		if provider, ok := l.(roomIDProvider); ok {
			if rid := provider.GetRoomID(); rid != "" {
				return rid
			}
		}
		u, err := url.Parse(l.GetRawUrl())
		if err != nil {
			return ""
		}
		return strings.Trim(u.Path, "/")
	case "快手":
		u, err := url.Parse(l.GetRawUrl())
		if err != nil {
			return ""
		}
		p := strings.Trim(u.Path, "/")
		p = strings.TrimPrefix(p, "u/")
		if idx := strings.IndexByte(p, '/'); idx >= 0 {
			p = p[:idx]
		}
		return p
	default:
		return ""
	}
}

func startDanmakuRoomSession(liveObj live.Live, platform, roomID string) (*danmakuRoomSession, error) {
	if !isDanmakuStreamSupported(platform) {
		return nil, errDanmakuPlatformUnsupported
	}
	liveID := liveObj.GetLiveId()
	cookies := extractLiveCookies(liveObj)
	logger := logrus.WithFields(logrus.Fields{
		"live_id":   liveID,
		"platform":  platform,
		"room_id":   roomID,
		"component": "danmaku_stream",
	})
	sessCtx, cancel := context.WithCancel(context.Background())
	sess := &danmakuRoomSession{
		liveID:      liveID,
		platform:    platform,
		roomID:      roomID,
		logger:      logger,
		subscribers: make(map[chan danmakuStreamEvent]struct{}),
		cancel:      cancel,
	}

	switch platform {
	case "抖音":
		c := dmdouyin.NewDouyinClient(
			roomID,
			cookies,
			func(user, content string) {
				sess.publish(danmakuStreamEvent{
					Type:    "danmaku",
					User:    user,
					Content: content,
				})
			},
			func(user, giftName string, num int) {
				sess.publish(danmakuStreamEvent{
					Type:    "gift",
					User:    user,
					Content: fmt.Sprintf("赠送 %s x%d", giftName, num),
				})
			},
			logger,
		)
		if err := c.Start(sessCtx); err != nil {
			cancel()
			return nil, err
		}
		sess.stopClient = c.Stop

	case "哔哩哔哩":
		roomIDInt, err := strconv.Atoi(roomID)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("invalid bilibili room id: %s", roomID)
		}
		c := dmbili.NewClient(roomIDInt, cookies, logger)
		c.OnDanmaku(func(msg dmbili.DanmakuMsg) {
			sess.publish(danmakuStreamEvent{
				Type:    "danmaku",
				User:    msg.Uname,
				Content: msg.Content,
				Ts:      msg.Timestamp,
			})
		})
		c.OnGift(func(msg dmbili.GiftMsg) {
			sess.publish(danmakuStreamEvent{
				Type:    "gift",
				User:    msg.Uname,
				Content: fmt.Sprintf("赠送 %s x%d", msg.GiftName, msg.Num),
				Ts:      msg.Timestamp,
			})
		})
		c.OnSuperChat(func(msg dmbili.SuperChatMsg) {
			sess.publish(danmakuStreamEvent{
				Type:    "sc",
				User:    msg.Uname,
				Content: fmt.Sprintf("[SC ¥%d] %s", msg.Price, msg.Message),
			})
		})
		c.OnGuardBuy(func(msg dmbili.GuardBuyMsg) {
			sess.publish(danmakuStreamEvent{
				Type:    "guard",
				User:    msg.Username,
				Content: fmt.Sprintf("开通了 %s x%d", msg.GiftName, msg.Num),
			})
		})
		if err := c.Start(); err != nil {
			cancel()
			return nil, err
		}
		sess.stopClient = c.Stop

	case "斗鱼":
		c := dmdouyu.NewDouyuClient(
			roomID,
			cookies,
			func(user, content string, _ int) {
				sess.publish(danmakuStreamEvent{
					Type:    "danmaku",
					User:    user,
					Content: content,
				})
			},
			func(user, giftName string, num int) {
				sess.publish(danmakuStreamEvent{
					Type:    "gift",
					User:    user,
					Content: fmt.Sprintf("赠送 %s x%d", giftName, num),
				})
			},
			logger,
		)
		if err := c.Start(sessCtx); err != nil {
			cancel()
			return nil, err
		}
		sess.stopClient = c.Stop

	case "快手":
		c := dmkuaishou.NewKuaishouClient(
			roomID,
			cookies,
			func(user, content string) {
				sess.publish(danmakuStreamEvent{
					Type:    "danmaku",
					User:    user,
					Content: content,
				})
			},
			func(user, giftName string, num int) {
				sess.publish(danmakuStreamEvent{
					Type:    "gift",
					User:    user,
					Content: fmt.Sprintf("赠送 %s x%d", giftName, num),
				})
			},
			logger,
		)
		if err := c.Start(sessCtx); err != nil {
			cancel()
			return nil, err
		}
		sess.stopClient = c.Stop
	}

	logger.Info("实时弹幕中继会话已启动")
	return sess, nil
}

func streamLiveDanmaku(w http.ResponseWriter, r *http.Request) {
	inst := instance.GetInstance(r.Context())
	vars := mux.Vars(r)
	liveObj, ok := inst.Lives.Get(types.LiveID(vars["id"]))
	if !ok {
		writeJsonWithStatusCode(w, http.StatusNotFound, commonResp{
			ErrNo:  http.StatusNotFound,
			ErrMsg: fmt.Sprintf("live id: %s can not find", vars["id"]),
		})
		return
	}

	platform := liveObj.GetPlatformCNName()
	if !isDanmakuStreamSupported(platform) {
		writeJsonWithStatusCode(w, http.StatusNotImplemented, commonResp{
			ErrNo:  http.StatusNotImplemented,
			ErrMsg: fmt.Sprintf("%s暂不支持实时弹幕流", platform),
		})
		return
	}

	roomID := extractDanmakuRoomID(liveObj, platform)
	if roomID == "" {
		writeJsonWithStatusCode(w, http.StatusBadRequest, commonResp{
			ErrNo:  http.StatusBadRequest,
			ErrMsg: fmt.Sprintf("无法解析房间号: %s", liveObj.GetRawUrl()),
		})
		return
	}

	sess, subCh, replay, err := liveDanmakuRelay.subscribe(liveObj, platform, roomID)
	if err != nil {
		if errors.Is(err, errDanmakuPlatformUnsupported) {
			writeJsonWithStatusCode(w, http.StatusNotImplemented, commonResp{
				ErrNo:  http.StatusNotImplemented,
				ErrMsg: fmt.Sprintf("%s暂不支持实时弹幕流", platform),
			})
			return
		}
		writeJsonWithStatusCode(w, http.StatusBadGateway, commonResp{
			ErrNo:  http.StatusBadGateway,
			ErrMsg: fmt.Sprintf("连接实时弹幕失败: %v", err),
		})
		return
	}
	defer liveDanmakuRelay.unsubscribe(sess, subCh)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	statusPayload, _ := json.Marshal(map[string]string{
		"state":    "connected",
		"platform": platform,
		"room_id":  roomID,
	})
	fmt.Fprintf(w, "event: status\ndata: %s\n\n", statusPayload)
	flusher.Flush()

	for _, ev := range replay {
		data, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		fmt.Fprintf(w, "event: danmaku\ndata: %s\n\n", data)
	}
	if len(replay) > 0 {
		flusher.Flush()
	}

	heartbeat := time.NewTicker(danmakuStreamHeartbeat)
	defer heartbeat.Stop()

	ctx := r.Context()
	hubDone := GetSSEHub().Done()

	for {
		select {
		case <-ctx.Done():
			return
		case <-hubDone:
			return
		case <-heartbeat.C:
			fmt.Fprintf(w, ":heartbeat\n\n")
			flusher.Flush()
		case ev, ok := <-subCh:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: danmaku\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}
