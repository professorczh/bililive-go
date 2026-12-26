package kuaishou

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"github.com/tidwall/gjson"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	ksUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	payloadTypeCSHeartbeat     = 1
	payloadTypeSCHeartbeatAck  = 101
	payloadTypeCSEnterRoom     = 200
	payloadTypeCSUserExit      = 202
	payloadTypeSCEnterRoomAck  = 300
	payloadTypeSCFeedPush      = 310
	payloadTypeSCLiveEnd       = 330

	compressionNone = 1
	compressionGzip = 2

	heartbeatInterval = 20 * time.Second
	giftCacheTTL      = 6 * time.Hour
)

var (
	regInitialState = regexp.MustCompile(`(?s)window\.__INITIAL_STATE__\s*=\s*(.*?)\s*;\s*\(function`)
	regUndefined    = regexp.MustCompile(`:\s*undefined\b`)

	giftCatalogMu        sync.RWMutex
	giftCatalog          map[int64]string
	giftCatalogUpdatedAt time.Time
)

// KuaishouClient 快手直播 WebSocket 弹幕客户端
type KuaishouClient struct {
	principalID string
	cookies     string
	kwfv1       string
	onDanmaku   func(user, content string)
	onGift      func(user, giftName string, num int)
	logger      *logrus.Entry
	httpClient  *http.Client

	mu       sync.Mutex
	writeMu  sync.Mutex
	conn     *websocket.Conn
	cancel   context.CancelFunc
	stopped  bool
	liveDone bool
}

// NewKuaishouClient 创建快手弹幕客户端
func NewKuaishouClient(
	principalID, cookies string,
	onDanmaku func(user, content string),
	onGift func(user, giftName string, num int),
	logger *logrus.Entry,
) *KuaishouClient {
	return &KuaishouClient{
		principalID: strings.TrimSpace(principalID),
		cookies:     strings.TrimSpace(cookies),
		kwfv1:       extractCookieValue(cookies, "kwfv1"),
		onDanmaku:   onDanmaku,
		onGift:      onGift,
		logger:      logger,
		httpClient: &http.Client{
			Timeout: 12 * time.Second,
		},
	}
}

func extractCookieValue(cookieStr, target string) string {
	for _, part := range strings.Split(cookieStr, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			continue
		}
		if strings.TrimSpace(part[:eq]) == target {
			return strings.TrimSpace(part[eq+1:])
		}
	}
	return ""
}

func (c *KuaishouClient) applyHeaders(req *http.Request, accept string) {
	req.Header.Set("User-Agent", ksUserAgent)
	req.Header.Set("Referer", "https://live.kuaishou.com/u/"+c.principalID)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.cookies != "" {
		req.Header.Set("Cookie", c.cookies)
	}
	// IMPORTANT: Kuaishou rejects Origin without kww (result: 2).
	// Only attach Origin when kwfv1/kww is present.
	if c.kwfv1 != "" {
		req.Header.Set("kww", c.kwfv1)
		req.Header.Set("Origin", "https://live.kuaishou.com")
	}
}

func (c *KuaishouClient) resolveLiveStreamID(ctx context.Context) (string, error) {
	if c.principalID == "" {
		return "", fmt.Errorf("kuaishou principalID is empty")
	}

	// Step A1: Room HTML __INITIAL_STATE__
	roomURL := "https://live.kuaishou.com/u/" + url.PathEscape(c.principalID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, roomURL, nil)
	if err == nil {
		c.applyHeaders(req, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		if resp, doErr := c.httpClient.Do(req); doErr == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && len(body) > 0 {
				if m := regInitialState.FindSubmatch(body); len(m) >= 2 {
					raw := regUndefined.ReplaceAll(bytes.TrimSpace(m[1]), []byte(": null"))
					id := strings.TrimSpace(gjson.GetBytes(raw, "liveroom.playList.0.liveStream.id").String())
					isLiving := gjson.GetBytes(raw, "liveroom.playList.0.isLiving").Bool()
					if id != "" && isLiving {
						return id, nil
					}
					if id != "" {
						return id, nil
					}
				}
			}
		}
	}

	// Step A2: Fallback to profile/public API
	apiURL := "https://live.kuaishou.com/live_api/profile/public?principalId=" + url.QueryEscape(c.principalID)
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	c.applyHeaders(req2, "application/json, text/plain, */*")
	resp2, err := c.httpClient.Do(req2)
	if err != nil {
		return "", fmt.Errorf("fetch kuaishou profile/public failed: %w", err)
	}
	defer resp2.Body.Close()
	body2, err := io.ReadAll(resp2.Body)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(gjson.GetBytes(body2, "data.live.liveStreamId").String())
	if id == "" {
		return "", fmt.Errorf("kuaishou room offline or liveStreamId unavailable: %s", c.principalID)
	}
	return id, nil
}

func (c *KuaishouClient) fetchWebSocketInfo(ctx context.Context, liveStreamID string) (string, []string, error) {
	apiURL := "https://live.kuaishou.com/live_api/liveroom/websocketinfo?caver=2&liveStreamId=" + url.QueryEscape(liveStreamID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", nil, err
	}
	c.applyHeaders(req, "application/json, text/plain, */*")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("fetch kuaishou websocketinfo failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}
	result := gjson.GetBytes(body, "data.result").Int()
	if result != 1 {
		return "", nil, fmt.Errorf("kuaishou websocketinfo returned result=%d (check cookie/kww)", result)
	}
	token := strings.TrimSpace(gjson.GetBytes(body, "data.token").String())
	urlResults := gjson.GetBytes(body, "data.websocketUrls").Array()
	urls := make([]string, 0, len(urlResults))
	for _, u := range urlResults {
		if s := strings.TrimSpace(u.String()); s != "" {
			urls = append(urls, s)
		}
	}
	if token == "" || len(urls) == 0 {
		return "", nil, fmt.Errorf("kuaishou websocketinfo missing token or websocketUrls")
	}
	return token, urls, nil
}

func (c *KuaishouClient) lookupGiftName(ctx context.Context, giftID int64) string {
	giftCatalogMu.RLock()
	if giftCatalog != nil && time.Since(giftCatalogUpdatedAt) < giftCacheTTL {
		name := giftCatalog[giftID]
		giftCatalogMu.RUnlock()
		if name != "" {
			return name
		}
		return fmt.Sprintf("礼物#%d", giftID)
	}
	giftCatalogMu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://live.kuaishou.com/live_api/emoji/allgifts", nil)
	if err != nil {
		return fmt.Sprintf("礼物#%d", giftID)
	}
	c.applyHeaders(req, "application/json, text/plain, */*")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Sprintf("礼物#%d", giftID)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Sprintf("礼物#%d", giftID)
	}

	catalog := make(map[int64]string)
	gjson.GetBytes(body, "data").ForEach(func(k, v gjson.Result) bool {
		id, parseErr := strconv.ParseInt(k.String(), 10, 64)
		if parseErr != nil {
			return true
		}
		if name := strings.TrimSpace(v.Get("giftName").String()); name != "" {
			catalog[id] = name
		}
		return true
	})

	if len(catalog) > 0 {
		giftCatalogMu.Lock()
		giftCatalog = catalog
		giftCatalogUpdatedAt = time.Now()
		giftCatalogMu.Unlock()
		if name := catalog[giftID]; name != "" {
			return name
		}
	}
	return fmt.Sprintf("礼物#%d", giftID)
}

func generatePageID() string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	var sb strings.Builder
	sb.Grow(32)
	for i := 0; i < 16; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			sb.WriteByte(chars[i%len(chars)])
		} else {
			sb.WriteByte(chars[n.Int64()])
		}
	}
	sb.WriteByte('_')
	sb.WriteString(strconv.FormatInt(time.Now().UnixMilli(), 10))
	return sb.String()
}

func encodeSocketMessage(payloadType int64, payload []byte) []byte {
	var out []byte
	out = protowire.AppendTag(out, 1, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(payloadType))
	out = protowire.AppendTag(out, 2, protowire.VarintType)
	out = protowire.AppendVarint(out, compressionNone)
	out = protowire.AppendTag(out, 3, protowire.BytesType)
	out = protowire.AppendBytes(out, payload)
	return out
}

func encodeEnterRoomMessage(token, liveStreamID, pageID string) []byte {
	var p []byte
	p = protowire.AppendTag(p, 1, protowire.BytesType)
	p = protowire.AppendString(p, token)
	p = protowire.AppendTag(p, 2, protowire.BytesType)
	p = protowire.AppendString(p, liveStreamID)
	p = protowire.AppendTag(p, 5, protowire.BytesType)
	p = protowire.AppendString(p, pageID)
	return encodeSocketMessage(payloadTypeCSEnterRoom, p)
}

func encodeHeartbeatMessage(tsMs int64) []byte {
	var p []byte
	p = protowire.AppendTag(p, 1, protowire.VarintType)
	p = protowire.AppendVarint(p, uint64(tsMs))
	return encodeSocketMessage(payloadTypeCSHeartbeat, p)
}

func decodeSocketMessage(raw []byte) (payloadType uint64, compression uint64, payload []byte, err error) {
	compression = compressionNone
	for len(raw) > 0 {
		num, wtype, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return 0, 0, nil, protowire.ParseError(n)
		}
		raw = raw[n:]
		switch {
		case num == 1 && wtype == protowire.VarintType:
			v, vn := protowire.ConsumeVarint(raw)
			if vn < 0 {
				return 0, 0, nil, protowire.ParseError(vn)
			}
			payloadType = v
			raw = raw[vn:]
		case num == 2 && wtype == protowire.VarintType:
			v, vn := protowire.ConsumeVarint(raw)
			if vn < 0 {
				return 0, 0, nil, protowire.ParseError(vn)
			}
			compression = v
			raw = raw[vn:]
		case num == 3 && wtype == protowire.BytesType:
			b, bn := protowire.ConsumeBytes(raw)
			if bn < 0 {
				return 0, 0, nil, protowire.ParseError(bn)
			}
			payload = b
			raw = raw[bn:]
		default:
			sn := protowire.ConsumeFieldValue(num, wtype, raw)
			if sn < 0 {
				return 0, 0, nil, protowire.ParseError(sn)
			}
			raw = raw[sn:]
		}
	}
	return payloadType, compression, payload, nil
}

func decodeSimpleUserName(raw []byte) string {
	for len(raw) > 0 {
		num, wtype, n := protowire.ConsumeTag(raw)
		if n < 0 {
			break
		}
		raw = raw[n:]
		if num == 2 && wtype == protowire.BytesType {
			b, bn := protowire.ConsumeBytes(raw)
			if bn < 0 {
				break
			}
			return string(b)
		}
		sn := protowire.ConsumeFieldValue(num, wtype, raw)
		if sn < 0 {
			break
		}
		raw = raw[sn:]
	}
	return ""
}

type ksComment struct {
	User    string
	Content string
}

type ksGift struct {
	User   string
	GiftID int64
	Combo  int
}

func decodeFeedPush(raw []byte) ([]ksComment, []ksGift, error) {
	var comments []ksComment
	var gifts []ksGift
	for len(raw) > 0 {
		num, wtype, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return comments, gifts, protowire.ParseError(n)
		}
		raw = raw[n:]
		if wtype == protowire.BytesType && (num == 5 || num == 9) {
			b, bn := protowire.ConsumeBytes(raw)
			if bn < 0 {
				return comments, gifts, protowire.ParseError(bn)
			}
			raw = raw[bn:]
			if num == 5 {
				var c ksComment
				sub := b
				for len(sub) > 0 {
					snum, swtype, sn := protowire.ConsumeTag(sub)
					if sn < 0 {
						break
					}
					sub = sub[sn:]
					if snum == 2 && swtype == protowire.BytesType {
						ub, ubn := protowire.ConsumeBytes(sub)
						if ubn < 0 {
							break
						}
						c.User = decodeSimpleUserName(ub)
						sub = sub[ubn:]
					} else if snum == 3 && swtype == protowire.BytesType {
						cb, cbn := protowire.ConsumeBytes(sub)
						if cbn < 0 {
							break
						}
						c.Content = string(cb)
						sub = sub[cbn:]
					} else {
						skip := protowire.ConsumeFieldValue(snum, swtype, sub)
						if skip < 0 {
							break
						}
						sub = sub[skip:]
					}
				}
				if c.Content != "" {
					comments = append(comments, c)
				}
			} else {
				var g ksGift
				sub := b
				for len(sub) > 0 {
					snum, swtype, sn := protowire.ConsumeTag(sub)
					if sn < 0 {
						break
					}
					sub = sub[sn:]
					if snum == 2 && swtype == protowire.BytesType {
						ub, ubn := protowire.ConsumeBytes(sub)
						if ubn < 0 {
							break
						}
						g.User = decodeSimpleUserName(ub)
						sub = sub[ubn:]
					} else if snum == 4 && swtype == protowire.VarintType {
						v, vn := protowire.ConsumeVarint(sub)
						if vn < 0 {
							break
						}
						g.GiftID = int64(v)
						sub = sub[vn:]
					} else if snum == 10 && swtype == protowire.VarintType {
						v, vn := protowire.ConsumeVarint(sub)
						if vn < 0 {
							break
						}
						g.Combo = int(v)
						sub = sub[vn:]
					} else {
						skip := protowire.ConsumeFieldValue(snum, swtype, sub)
						if skip < 0 {
							break
						}
						sub = sub[skip:]
					}
				}
				if g.GiftID > 0 {
					if g.Combo <= 0 {
						g.Combo = 1
					}
					gifts = append(gifts, g)
				}
			}
		} else {
			skip := protowire.ConsumeFieldValue(num, wtype, raw)
			if skip < 0 {
				return comments, gifts, protowire.ParseError(skip)
			}
			raw = raw[skip:]
		}
	}
	return comments, gifts, nil
}

func (c *KuaishouClient) dialAndEnter(ctx context.Context) (*websocket.Conn, error) {
	liveStreamID, err := c.resolveLiveStreamID(ctx)
	if err != nil {
		return nil, err
	}
	token, wsURLs, err := c.fetchWebSocketInfo(ctx, liveStreamID)
	if err != nil {
		return nil, err
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
	}
	reqHeader := http.Header{}
	reqHeader.Set("Origin", "https://live.kuaishou.com")
	reqHeader.Set("User-Agent", ksUserAgent)

	var lastErr error
	for _, wsURL := range wsURLs {
		conn, _, dialErr := dialer.DialContext(ctx, wsURL, reqHeader)
		if dialErr != nil {
			lastErr = dialErr
			continue
		}
		enterMsg := encodeEnterRoomMessage(token, liveStreamID, generatePageID())
		if wErr := conn.WriteMessage(websocket.BinaryMessage, enterMsg); wErr != nil {
			conn.Close()
			lastErr = wErr
			continue
		}
		return conn, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no websocket urls available")
	}
	return nil, lastErr
}

// Start 同步建立首次连接并进入房间，随后在后台维持心跳与断线重连。
func (c *KuaishouClient) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return fmt.Errorf("kuaishou client already stopped")
	}
	innerCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.mu.Unlock()

	conn, err := c.dialAndEnter(innerCtx)
	if err != nil {
		cancel()
		return err
	}

	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		conn.Close()
		cancel()
		return fmt.Errorf("kuaishou client stopped during start")
	}
	c.conn = conn
	c.mu.Unlock()

	if c.logger != nil {
		c.logger.Info("快手弹幕 WebSocket 连接已建立")
	}

	go c.runLoop(innerCtx, conn)
	return nil
}

func (c *KuaishouClient) writeBinary(conn *websocket.Conn, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	return conn.WriteMessage(websocket.BinaryMessage, data)
}

func (c *KuaishouClient) runLoop(ctx context.Context, conn *websocket.Conn) {
	backoffs := []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	attempt := 0

	for {
		ended := c.serveConn(ctx, conn)
		if ended || ctx.Err() != nil {
			return
		}
		wait := backoffs[attempt]
		if attempt < len(backoffs)-1 {
			attempt++
		}
		if c.logger != nil {
			c.logger.Warnf("快手弹幕连接断开，%s 后重连...", wait)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		newConn, err := c.dialAndEnter(ctx)
		if err != nil {
			if c.logger != nil {
				c.logger.WithError(err).Warn("快手弹幕重连失败")
			}
			continue
		}
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			newConn.Close()
			return
		}
		c.conn = newConn
		c.mu.Unlock()
		conn = newConn
		attempt = 0
		if c.logger != nil {
			c.logger.Info("快手弹幕重连成功")
		}
	}
}

func (c *KuaishouClient) serveConn(ctx context.Context, conn *websocket.Conn) bool {
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := c.writeBinary(conn, encodeHeartbeatMessage(time.Now().UnixMilli())); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	defer func() {
		_ = conn.Close()
		<-hbDone
	}()

	for {
		if ctx.Err() != nil {
			return true
		}
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return false
		}
		if msgType != websocket.BinaryMessage {
			continue
		}
		ptype, ctype, payload, err := decodeSocketMessage(data)
		if err != nil {
			continue
		}
		switch ptype {
		case payloadTypeSCHeartbeatAck, payloadTypeSCEnterRoomAck:
			continue
		case payloadTypeSCLiveEnd:
			if c.logger != nil {
				c.logger.Info("收到快手下播信号 (SC_LIVE_END)，停止弹幕监听")
			}
			c.mu.Lock()
			c.liveDone = true
			c.mu.Unlock()
			return true
		case payloadTypeSCFeedPush:
			if ctype == compressionGzip && len(payload) > 0 {
				gr, gErr := gzip.NewReader(bytes.NewReader(payload))
				if gErr != nil {
					continue
				}
				decompressed, rErr := io.ReadAll(gr)
				_ = gr.Close()
				if rErr != nil {
					continue
				}
				payload = decompressed
			}
			comments, gifts, dErr := decodeFeedPush(payload)
			if dErr != nil {
				continue
			}
			if c.onDanmaku != nil {
				for _, cm := range comments {
					c.onDanmaku(cm.User, cm.Content)
				}
			}
			if c.onGift != nil {
				for _, g := range gifts {
					name := c.lookupGiftName(ctx, g.GiftID)
					c.onGift(g.User, name, g.Combo)
				}
			}
		}
	}
}

// Stop 幂等停止快手弹幕客户端。
func (c *KuaishouClient) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	cancel := c.cancel
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = c.writeBinary(conn, encodeSocketMessage(payloadTypeCSUserExit, nil))
		_ = conn.Close()
	}
}
