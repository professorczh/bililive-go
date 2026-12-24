package weibolive

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bililive-go/bililive-go/src/pkg/utils"
	"github.com/hr3lxphr6j/requests"
	"github.com/tidwall/gjson"

	"github.com/bililive-go/bililive-go/src/live"
	"github.com/bililive-go/bililive-go/src/live/internal"
)

const (
	domain = "weibo.com"
	cnName = "微博直播"

	liveurl          = "https://weibo.com/l/!/2/wblive/room/show_pc_live.json?live_id="
	visitorGenURL    = "https://visitor.passport.weibo.cn/visitor/genvisitor2"
	mobileTimeline   = "https://m.weibo.cn/api/container/getIndex"
	profileInfoURL   = "https://weibo.com/ajax/profile/info"
	weiboChromeUA    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	visitorCookieTTL = 6 * time.Hour
)

var (
	liveIDReg      = regexp.MustCompile(`(1022|1042152):[0-9]+`)
	uidPathReg     = regexp.MustCompile(`^/(?:u/)?([0-9]+)/?$`)
	visitorCbReg   = regexp.MustCompile(`visitor_gray_callback\((.*)\)`)
	qualityFlvReg  = regexp.MustCompile(`_wb[\d]+avc\.flv`)
	visitorMu      sync.Mutex
	visitorSUB     string
	visitorSUBP    string
	visitorExpires time.Time
)

func init() {
	live.Register(domain, new(builder))
}

type builder struct{}

func (b *builder) Build(url *url.URL) (live.Live, error) {
	return &Live{
		BaseLive: internal.NewBaseLive(url),
	}, nil
}

type Live struct {
	internal.BaseLive
	mu           sync.Mutex
	roomID       string
	uid          string
	activeLiveID string
	lastHostName string
	lastRoomName string
	lastCookie   string
}

func (l *Live) parseTarget() (isUIDMode bool, target string, err error) {
	if match := liveIDReg.FindString(l.Url.String()); match != "" {
		return false, match, nil
	}
	if m := uidPathReg.FindStringSubmatch(l.Url.Path); len(m) == 2 {
		return true, m[1], nil
	}
	paths := strings.Split(strings.Trim(l.Url.Path, "/"), "/")
	if len(paths) > 0 && paths[len(paths)-1] != "" {
		return false, paths[len(paths)-1], nil
	}
	return false, "", live.ErrRoomUrlIncorrect
}

func (l *Live) configuredCookies() map[string]string {
	cookieKVs := make(map[string]string)
	if l.Options == nil || l.Options.Cookies == nil {
		return cookieKVs
	}
	for _, item := range l.Options.Cookies.Cookies(l.Url) {
		if item.Name != "" && item.Value != "" {
			cookieKVs[item.Name] = item.Value
		}
	}
	return cookieKVs
}

func cookieHeaderString(kvs map[string]string) string {
	if len(kvs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(kvs))
	for k, v := range kvs {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

func getVisitorCookies(session *requests.Session, forceRefresh bool) (map[string]string, error) {
	visitorMu.Lock()
	defer visitorMu.Unlock()

	if !forceRefresh && visitorSUB != "" && time.Now().Before(visitorExpires) {
		out := map[string]string{"SUB": visitorSUB}
		if visitorSUBP != "" {
			out["SUBP"] = visitorSUBP
		}
		return out, nil
	}

	form := url.Values{}
	form.Set("cb", "visitor_gray_callback")
	form.Set("ver", "20250916")
	form.Set("request_id", "1234567890abcdef1234567890abcdef")
	form.Set("tid", "")
	form.Set("from", "weibo")
	form.Set("webdriver", "false")
	form.Set("rid", "0123456789abcdef")
	form.Set("return_url", "https://weibo.com/u/6335145948")

	resp, err := session.Post(
		visitorGenURL,
		requests.UserAgent(weiboChromeUA),
		requests.Headers(map[string]any{
			"Referer":      "https://visitor.passport.weibo.cn/",
			"Content-Type": "application/x-www-form-urlencoded",
		}),
		requests.Body(strings.NewReader(form.Encode())),
	)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("genvisitor2 http %d", resp.StatusCode)
	}
	body, err := resp.Bytes()
	if err != nil {
		return nil, err
	}
	m := visitorCbReg.FindSubmatch(body)
	if len(m) < 2 {
		return nil, fmt.Errorf("genvisitor2 unexpected body")
	}
	sub := gjson.GetBytes(m[1], "data.sub").String()
	subp := gjson.GetBytes(m[1], "data.subp").String()
	if sub == "" {
		return nil, fmt.Errorf("genvisitor2 empty sub")
	}
	visitorSUB = sub
	visitorSUBP = subp
	visitorExpires = time.Now().Add(visitorCookieTTL)

	out := map[string]string{"SUB": visitorSUB}
	if visitorSUBP != "" {
		out["SUBP"] = visitorSUBP
	}
	return out, nil
}

func (l *Live) doShowPcLive(liveID, referer string, cookies map[string]string) ([]byte, error) {
	opts := []requests.RequestOption{
		requests.UserAgent(weiboChromeUA),
		requests.Headers(map[string]any{
			"Referer": referer,
			"Accept":  "application/json, text/plain, */*",
		}),
	}
	if len(cookies) > 0 {
		opts = append(opts, requests.Cookies(cookies))
	}
	resp, err := l.RequestSession.Get(liveurl+liveID, opts...)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("show_pc_live http %d", resp.StatusCode)
	}
	body, err := resp.Bytes()
	if err != nil {
		return nil, err
	}
	if !gjson.ValidBytes(body) || gjson.GetBytes(body, "error_code").Int() != 0 {
		return nil, fmt.Errorf("show_pc_live error_code=%d", gjson.GetBytes(body, "error_code").Int())
	}
	return body, nil
}

func (l *Live) fetchShowPcLive(liveID string) ([]byte, map[string]string, error) {
	referer := "https://weibo.com/l/wblive/p/show/" + liveID
	cfgCookies := l.configuredCookies()
	if len(cfgCookies) > 0 {
		if body, err := l.doShowPcLive(liveID, referer, cfgCookies); err == nil {
			return body, cfgCookies, nil
		}
	}
	if vck, err := getVisitorCookies(l.RequestSession, false); err == nil {
		if body, err := l.doShowPcLive(liveID, referer, vck); err == nil {
			return body, vck, nil
		}
	}
	vck, err := getVisitorCookies(l.RequestSession, true)
	if err != nil {
		return nil, nil, err
	}
	body, err := l.doShowPcLive(liveID, referer, vck)
	if err != nil {
		return nil, nil, err
	}
	return body, vck, nil
}

type liveCandidate struct {
	liveID    string
	createdAt time.Time
}

func (l *Live) doTimeline(uid string, cookies map[string]string) ([]liveCandidate, error) {
	opts := []requests.RequestOption{
		requests.UserAgent(weiboChromeUA),
		requests.Headers(map[string]any{
			"Referer": "https://m.weibo.cn/u/" + uid,
			"Accept":  "application/json, text/plain, */*",
		}),
		requests.Query("type", "uid"),
		requests.Query("value", uid),
		requests.Query("containerid", "107603"+uid),
	}
	if len(cookies) > 0 {
		opts = append(opts, requests.Cookies(cookies))
	}
	resp, err := l.RequestSession.Get(mobileTimeline, opts...)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("m.weibo.cn http %d", resp.StatusCode)
	}
	body, err := resp.Bytes()
	if err != nil {
		return nil, err
	}
	if !gjson.ValidBytes(body) || gjson.GetBytes(body, "ok").Int() != 1 {
		return nil, fmt.Errorf("m.weibo.cn ok!=1")
	}

	seen := make(map[string]bool)
	cands := make([]liveCandidate, 0, 4)
	gjson.GetBytes(body, "data.cards").ForEach(func(_, card gjson.Result) bool {
		mblog := card.Get("mblog")
		if !mblog.Exists() {
			return true
		}
		// Skip reposts to avoid tracking another account's stream
		if mblog.Get("retweeted_status").Exists() {
			return true
		}
		pi := mblog.Get("page_info")
		if pi.Get("type").String() != "live" {
			return true
		}
		rawURL := pi.Get("page_url").String()
		if rawURL == "" {
			rawURL = pi.Get("media_info.stream_url").String()
		}
		match := liveIDReg.FindString(rawURL)
		if match == "" || seen[match] {
			return true
		}
		seen[match] = true
		var ts time.Time
		if created := mblog.Get("created_at").String(); created != "" {
			if parsed, pErr := time.Parse(time.RubyDate, created); pErr == nil {
				ts = parsed
			}
		}
		cands = append(cands, liveCandidate{liveID: match, createdAt: ts})
		return true
	})

	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].createdAt.After(cands[j].createdAt)
	})
	if len(cands) > 3 {
		cands = cands[:3]
	}
	return cands, nil
}

func (l *Live) fetchTimelineLiveCandidates(uid string) ([]liveCandidate, error) {
	cfgCookies := l.configuredCookies()
	if len(cfgCookies) > 0 {
		if cands, err := l.doTimeline(uid, cfgCookies); err == nil {
			return cands, nil
		}
	}
	if vck, err := getVisitorCookies(l.RequestSession, false); err == nil {
		if cands, err := l.doTimeline(uid, vck); err == nil {
			return cands, nil
		}
	}
	vck, err := getVisitorCookies(l.RequestSession, true)
	if err != nil {
		return nil, err
	}
	return l.doTimeline(uid, vck)
}

func (l *Live) fetchProfileScreenName(uid string) string {
	tryFetch := func(cookies map[string]string) string {
		opts := []requests.RequestOption{
			requests.UserAgent(weiboChromeUA),
			requests.Headers(map[string]any{
				"Referer": "https://weibo.com/u/" + uid,
				"Accept":  "application/json, text/plain, */*",
			}),
			requests.Query("uid", uid),
		}
		if len(cookies) > 0 {
			opts = append(opts, requests.Cookies(cookies))
		}
		resp, err := l.RequestSession.Get(profileInfoURL, opts...)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return ""
		}
		body, err := resp.Bytes()
		if err != nil || !gjson.ValidBytes(body) || gjson.GetBytes(body, "ok").Int() != 1 {
			return ""
		}
		return gjson.GetBytes(body, "data.user.screen_name").String()
	}

	if cfg := l.configuredCookies(); len(cfg) > 0 {
		if name := tryFetch(cfg); name != "" {
			return name
		}
	}
	if vck, err := getVisitorCookies(l.RequestSession, false); err == nil {
		if name := tryFetch(vck); name != "" {
			return name
		}
	}
	return ""
}

func parseWeiboPaid(body []byte, isLive bool) bool {
	if !isLive {
		return false
	}
	flv := gjson.GetBytes(body, "data.live_origin_flv_url").String()
	hls := gjson.GetBytes(body, "data.live_origin_hls_url").String()
	if flv != "" || hls != "" {
		return false
	}
	watchLimit := gjson.GetBytes(body, "data.watch_limit").Int()
	hasPayDialog := gjson.GetBytes(body, "data.pay_dialog_info").Exists()
	return watchLimit > 0 || hasPayDialog
}

func parseWeiboStartSec(body []byte) int64 {
	st := gjson.GetBytes(body, "data.startTime").Int()
	if st <= 0 {
		return 0
	}
	if st > 1_000_000_000_000 {
		return st / 1000
	}
	return st
}

func uidMatches(body []byte, targetUID string) bool {
	got := gjson.GetBytes(body, "data.user.uid").String()
	if got == "" || targetUID == "" {
		return true
	}
	return got == targetUID
}

// FetchReplayInfo queries show_pc_live for a finished Weibo live ID and returns replay metadata.
func (l *Live) FetchReplayInfo(liveID string) (replayURL string, startSec int64, host string, title string) {
	if liveID == "" {
		return "", 0, "", ""
	}
	body, _, err := l.fetchShowPcLive(liveID)
	if err != nil {
		return "", 0, "", ""
	}
	return gjson.GetBytes(body, "data.replay_origin_url").String(),
		parseWeiboStartSec(body),
		gjson.GetBytes(body, "data.user.screenName").String(),
		gjson.GetBytes(body, "data.title").String()
}

func (l *Live) GetInfo() (info *live.Info, err error) {
	isUIDMode, target, err := l.parseTarget()
	if err != nil {
		return nil, live.ErrRoomNotExist
	}

	if !isUIDMode {
		l.mu.Lock()
		l.roomID = target
		l.mu.Unlock()
		body, usedCk, err := l.fetchShowPcLive(target)
		if err != nil {
			return nil, live.ErrRoomNotExist
		}
		l.mu.Lock()
		l.lastCookie = cookieHeaderString(usedCk)
		l.mu.Unlock()
		isLive := gjson.GetBytes(body, "data.status").Int() == 1
		return &live.Info{
			Live:              l,
			HostName:          gjson.GetBytes(body, "data.user.screenName").String(),
			RoomName:          gjson.GetBytes(body, "data.title").String(),
			Status:            isLive,
			ApiPaidLive:       parseWeiboPaid(body, isLive),
			PlatformStartTime: parseWeiboStartSec(body),
			ActiveLiveUrl:     l.Url.String(),
			CustomLiveId:      "weibolive/" + target,
		}, nil
	}

	// UID profile monitoring mode
	l.mu.Lock()
	l.uid = target
	activeID := l.activeLiveID
	l.mu.Unlock()

	var endedLiveID, endedReplayURL string
	var endedStart int64

	// 1. If we already locked an active live session, poll only show_pc_live until it ends.
	if activeID != "" {
		if body, usedCk, fErr := l.fetchShowPcLive(activeID); fErr == nil && uidMatches(body, target) {
			status := gjson.GetBytes(body, "data.status").Int()
			hostName := gjson.GetBytes(body, "data.user.screenName").String()
			roomName := gjson.GetBytes(body, "data.title").String()
			l.mu.Lock()
			if hostName != "" {
				l.lastHostName = hostName
			}
			if roomName != "" {
				l.lastRoomName = roomName
			}
			l.lastCookie = cookieHeaderString(usedCk)
			l.mu.Unlock()
			if status == 1 {
				return &live.Info{
					Live:              l,
					HostName:          hostName,
					RoomName:          roomName,
					Status:            true,
					ApiPaidLive:       parseWeiboPaid(body, true),
					PlatformStartTime: parseWeiboStartSec(body),
					ActiveLiveUrl:     "https://weibo.com/l/wblive/p/show/" + activeID,
					CustomLiveId:      "weibolive/uid/" + target,
				}, nil
			}
			endedLiveID = activeID
			endedReplayURL = gjson.GetBytes(body, "data.replay_origin_url").String()
			endedStart = parseWeiboStartSec(body)
		}
		l.mu.Lock()
		l.activeLiveID = ""
		l.mu.Unlock()
	}

	// 2. Scan mobile timeline for latest non-repost live posts (sorted by created_at desc).
	cands, tErr := l.fetchTimelineLiveCandidates(target)
	if tErr == nil {
		for idx, cand := range cands {
			body, usedCk, fErr := l.fetchShowPcLive(cand.liveID)
			if fErr != nil || !uidMatches(body, target) {
				continue
			}
			hostName := gjson.GetBytes(body, "data.user.screenName").String()
			roomName := gjson.GetBytes(body, "data.title").String()
			status := gjson.GetBytes(body, "data.status").Int()
			l.mu.Lock()
			if idx == 0 || l.lastHostName == "" {
				if hostName != "" {
					l.lastHostName = hostName
				}
				if roomName != "" {
					l.lastRoomName = roomName
				}
			}
			l.lastCookie = cookieHeaderString(usedCk)
			if status == 1 {
				l.activeLiveID = cand.liveID
				l.lastHostName = hostName
				l.lastRoomName = roomName
				l.mu.Unlock()
				return &live.Info{
					Live:              l,
					HostName:          hostName,
					RoomName:          roomName,
					Status:            true,
					ApiPaidLive:       parseWeiboPaid(body, true),
					PlatformStartTime: parseWeiboStartSec(body),
					ActiveLiveUrl:     "https://weibo.com/l/wblive/p/show/" + cand.liveID,
					CustomLiveId:      "weibolive/uid/" + target,
				}, nil
			}
			l.mu.Unlock()
		}
	}

	// 3. Offline fallback display metadata
	l.mu.Lock()
	hostName := l.lastHostName
	roomName := l.lastRoomName
	l.mu.Unlock()

	if hostName == "" {
		if fetched := l.fetchProfileScreenName(target); fetched != "" {
			hostName = fetched
			l.mu.Lock()
			l.lastHostName = fetched
			l.mu.Unlock()
		}
	}
	if roomName == "" {
		roomName = "暂无开播"
	}
	if tErr != nil && hostName == "" {
		return nil, tErr
	}
	return &live.Info{
		Live:           l,
		HostName:       hostName,
		RoomName:       roomName,
		Status:         false,
		ApiPaidLive:    false,
		EndedLiveID:    endedLiveID,
		EndedReplayUrl: endedReplayURL,
		EndedStartTime: endedStart,
		CustomLiveId:   "weibolive/uid/" + target,
	}, nil
}

func (l *Live) resolveStreamInfos() ([]*live.StreamUrlInfo, error) {
	isUIDMode, target, err := l.parseTarget()
	if err != nil {
		return nil, live.ErrRoomNotExist
	}

	liveID := target
	if isUIDMode {
		l.mu.Lock()
		liveID = l.activeLiveID
		l.mu.Unlock()
		if liveID == "" {
			if _, iErr := l.GetInfo(); iErr != nil {
				return nil, iErr
			}
			l.mu.Lock()
			liveID = l.activeLiveID
			l.mu.Unlock()
		}
		if liveID == "" {
			return nil, live.ErrLiveOffline
		}
	}

	body, usedCk, err := l.fetchShowPcLive(liveID)
	if err != nil {
		return nil, live.ErrRoomNotExist
	}
	referer := "https://weibo.com/l/wblive/p/show/" + liveID

	streamurl := gjson.GetBytes(body, "data.live_origin_flv_url").String()
	format := "flv"
	if streamurl == "" {
		streamurl = gjson.GetBytes(body, "data.live_origin_hls_url").String()
		format = "hls"
	}
	// Only allow replay fallback for explicit single-live room URLs.
	if streamurl == "" && !isUIDMode {
		streamurl = gjson.GetBytes(body, "data.replay_origin_url").String()
		format = "mp4"
	}
	if streamurl == "" {
		if parseWeiboPaid(body, gjson.GetBytes(body, "data.status").Int() == 1) {
			return nil, fmt.Errorf("paid weibo live requires authorized cookie")
		}
		return nil, live.ErrLiveOffline
	}

	queryParams := l.Url.Query()
	quality := queryParams.Get("q")
	if quality != "" && strings.Contains(streamurl, ".flv") {
		targetQuality := "_wb" + quality + "avc.flv"
		if qualityFlvReg.MatchString(streamurl) {
			streamurl = qualityFlvReg.ReplaceAllString(streamurl, targetQuality)
		} else {
			streamurl = strings.ReplaceAll(streamurl, ".flv", targetQuality)
		}
		l.GetLogger().Info("weibo stream quality fixed: " + streamurl)
	}

	urls, err := utils.GenUrls(streamurl)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"User-Agent": weiboChromeUA,
		"Referer":    referer,
	}
	if ckStr := cookieHeaderString(usedCk); ckStr != "" {
		headers["Cookie"] = ckStr
	} else {
		l.mu.Lock()
		if l.lastCookie != "" {
			headers["Cookie"] = l.lastCookie
		}
		l.mu.Unlock()
	}

	width := int(gjson.GetBytes(body, "data.width").Int())
	height := int(gjson.GetBytes(body, "data.height").Int())
	qName := "原画"
	if height > 0 {
		qName = strconv.Itoa(height) + "p"
	}

	infos := make([]*live.StreamUrlInfo, 0, len(urls))
	for _, u := range urls {
		infos = append(infos, &live.StreamUrlInfo{
			Url:                  u,
			Name:                 qName + " - " + format,
			Quality:              qName,
			Format:               format,
			Width:                width,
			Height:               height,
			HeadersForDownloader: headers,
		})
	}
	return infos, nil
}

func (l *Live) GetStreamUrls() (us []*url.URL, err error) {
	infos, err := l.resolveStreamInfos()
	if err != nil {
		return nil, err
	}
	us = make([]*url.URL, 0, len(infos))
	for _, s := range infos {
		if s != nil && s.Url != nil {
			us = append(us, s.Url)
		}
	}
	return us, nil
}

func (l *Live) GetStreamInfos() ([]*live.StreamUrlInfo, error) {
	return l.resolveStreamInfos()
}

func (l *Live) GetPlatformCNName() string {
	return cnName
}
