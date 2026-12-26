package kuaishou

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/hr3lxphr6j/requests"
	"github.com/tidwall/gjson"

	"github.com/bililive-go/bililive-go/src/live"
	"github.com/bililive-go/bililive-go/src/live/internal"
	"github.com/bililive-go/bililive-go/src/pkg/utils"
)

const (
	domain = "live.kuaishou.com"
	cnName = "快手"

	regRenderData    = `window\.__INITIAL_STATE__ *= *(.*?) *; *\(`
	defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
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
}

func (l *Live) cookieMap() map[string]string {
	cookies := l.Options.Cookies.Cookies(l.Url)
	cookieKVs := make(map[string]string)
	for _, item := range cookies {
		cookieKVs[item.Name] = item.Value
	}
	return cookieKVs
}

func (l *Live) principalID() string {
	p := strings.Trim(l.Url.Path, "/")
	p = strings.TrimPrefix(p, "u/")
	if idx := strings.IndexByte(p, '/'); idx >= 0 {
		p = p[:idx]
	}
	return p
}

func (l *Live) fetchProfileLive(cookieKVs map[string]string) (*gjson.Result, error) {
	pid := l.principalID()
	if pid == "" {
		return nil, fmt.Errorf("empty principalId from url: %s", l.Url.String())
	}
	apiURL := "https://live.kuaishou.com/live_api/profile/public?principalId=" + url.QueryEscape(pid)
	resp, err := l.RequestSession.Get(
		apiURL,
		live.CommonUserAgent,
		requests.Cookies(cookieKVs),
		requests.Header("Referer", l.Url.String()),
	)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("profile/public status: %d", resp.StatusCode)
	}
	body, err := resp.Text()
	if err != nil {
		return nil, err
	}
	result := gjson.Parse(body)
	return &result, nil
}

func (l *Live) getData() (*gjson.Result, error) {
	cookieKVs := l.cookieMap()
	resp, err := l.RequestSession.Get(l.Url.String(), live.CommonUserAgent, requests.Cookies(cookieKVs))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, live.ErrRoomNotExist
	default:
		return nil, fmt.Errorf("failed to get page, code: %v, %w", code, live.ErrInternalError)
	}

	body, err := resp.Text()
	if err != nil {
		return nil, err
	}
	rawData := utils.Match1(regRenderData, body)
	if rawData == "" {
		return nil, fmt.Errorf("failed to get RENDER_DATA from page, %w", live.ErrInternalError)
	}
	unescapedRawData, err := url.QueryUnescape(rawData)
	if err != nil {
		return nil, err
	}
	result := gjson.Parse(unescapedRawData)
	return &result, nil
}

func (l *Live) GetInfo() (info *live.Info, err error) {
	data, err := l.getData()
	if err != nil {
		return nil, err
	}
	hostName := data.Get("liveroom.playList.0.author.name").String()
	roomName := data.Get("liveroom.playList.0.liveStream.caption").String()
	status := data.Get("liveroom.playList.0.isLiving").Bool()
	var platformStartTime int64

	if status && (roomName == "" || platformStartTime == 0) {
		if prof, pErr := l.fetchProfileLive(l.cookieMap()); pErr == nil && prof != nil {
			if roomName == "" {
				if caption := strings.TrimSpace(prof.Get("data.live.caption").String()); caption != "" {
					roomName = caption
				}
			}
			startMs := prof.Get("data.live.statrtTime").Int()
			if startMs == 0 {
				startMs = prof.Get("data.live.startTime").Int()
			}
			if startMs > 1e12 {
				platformStartTime = startMs / 1000
			} else if startMs > 0 {
				platformStartTime = startMs
			}
			if hostName == "" {
				hostName = strings.TrimSpace(prof.Get("data.live.author.name").String())
			}
		}
	}

	if roomName == "" && hostName != "" {
		roomName = hostName + "的直播间"
	}

	info = &live.Info{
		Live:              l,
		HostName:          hostName,
		RoomName:          roomName,
		Status:            status,
		PlatformStartTime: platformStartTime,
	}
	return
}

func (l *Live) resolveStreamInfos() ([]*live.StreamUrlInfo, error) {
	cookieKVs := l.cookieMap()
	headers := map[string]string{
		"User-Agent": defaultUserAgent,
		"Referer":    l.Url.String(),
	}
	if len(cookieKVs) > 0 {
		parts := make([]string, 0, len(cookieKVs))
		for k, v := range cookieKVs {
			parts = append(parts, k+"="+v)
		}
		sort.Strings(parts)
		headers["Cookie"] = strings.Join(parts, "; ")
	}

	var reps []gjson.Result
	if data, err := l.getData(); err == nil && data != nil {
		reps = data.Get("liveroom.playList.0.liveStream.playUrls.h264.adaptationSet.representation").Array()
	}
	if len(reps) == 0 {
		if prof, err := l.fetchProfileLive(cookieKVs); err == nil && prof != nil {
			reps = prof.Get("data.live.playUrls.0.adaptationSet.representation").Array()
		}
	}

	infos := make([]*live.StreamUrlInfo, 0, len(reps))
	for _, item := range reps {
		rawURL := strings.TrimSpace(item.Get("url").String())
		if rawURL == "" {
			continue
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		qualityName := strings.TrimSpace(item.Get("name").String())
		if qualityName == "" {
			qualityName = strings.TrimSpace(item.Get("shortName").String())
		}
		if qualityName == "" {
			qualityName = strings.TrimSpace(item.Get("qualityType").String())
		}
		bitrate := int(item.Get("bitrate").Int())
		name := qualityName
		if name == "" {
			name = "FLV"
		}
		if bitrate > 0 {
			name = fmt.Sprintf("%s (%dkbps)", name, bitrate)
		}
		infos = append(infos, &live.StreamUrlInfo{
			Url:                  u,
			Name:                 name,
			Quality:              qualityName,
			Format:               "flv",
			Bitrate:              bitrate,
			HeadersForDownloader: headers,
		})
	}
	if len(infos) == 0 {
		return nil, fmt.Errorf("no available kuaishou stream urls")
	}
	sort.SliceStable(infos, func(i, j int) bool {
		return infos[i].Bitrate > infos[j].Bitrate
	})
	return infos, nil
}

func (l *Live) GetStreamInfos() ([]*live.StreamUrlInfo, error) {
	return l.resolveStreamInfos()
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

func (l *Live) GetPlatformCNName() string {
	return cnName
}
