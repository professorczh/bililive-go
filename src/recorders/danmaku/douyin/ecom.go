package douyin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sirupsen/logrus"
	"google.golang.org/protobuf/encoding/protowire"
)

// ErrEcomAuthRequired indicates the promotions HTTP endpoint rejected the request
// because the cookie is missing or expired (code == "10001010A").
var ErrEcomAuthRequired = errors.New("douyin ecom api requires login cookie")

const (
	maxEcomPages          = 4
	ecomPageLimit         = 50
	maxEcomWSSEventsSaved = 500
	maxEcomSellPoints     = 5
)

// EcomRoomMeta holds room identifiers needed to query Douyin promotions API.
type EcomRoomMeta struct {
	RoomID           string `json:"room_id"`
	AuthorID         string `json:"author_id"`
	SecAuthorID      string `json:"sec_author_id"`
	HasCommerceGoods bool   `json:"has_commerce_goods"`
	CartTotal        int    `json:"cart_total"`
	OnlineCount      int64  `json:"online_count,omitempty"`
	OnlineCountStr   string `json:"online_count_str,omitempty"`
	LikeCount        int64  `json:"like_count,omitempty"`
}

// EcomProduct represents a single product inside the Douyin live shopping cart (小黄车).
type EcomProduct struct {
	PromotionID string   `json:"promotion_id"`
	ProductID   string   `json:"product_id"`
	Index       int      `json:"index"`
	Title       string   `json:"title"`
	Cover       string   `json:"cover,omitempty"`
	DetailURL   string   `json:"detail_url,omitempty"`
	ShopID      int64    `json:"shop_id,omitempty"`
	InStock     bool     `json:"in_stock"`
	Status      int      `json:"status,omitempty"`
	ExplainType int      `json:"explain_type,omitempty"`
	SellPoints  []string `json:"sell_points,omitempty"`
}

// EcomSnapshot is a point-in-time snapshot from live/promotions/page/.
type EcomSnapshot struct {
	FetchedAt    time.Time     `json:"fetched_at"`
	HasCart      bool          `json:"has_cart"`
	Total        int           `json:"total"`
	TopPromotion *EcomProduct  `json:"top_promotion,omitempty"`
	Products     []EcomProduct `json:"products"`
}

// EcomEvent records a single e-commerce state transition or WSS event.
type EcomEvent struct {
	Time        string  `json:"time"`
	TimeSec     float64 `json:"time_sec"`
	Type        string  `json:"type"` // cart_open, cart_close, product_add, product_remove, stock_change, popup_change, wss_ecom
	PromotionID string  `json:"promotion_id,omitempty"`
	ProductID   string  `json:"product_id,omitempty"`
	Index       int     `json:"index,omitempty"`
	Title       string  `json:"title,omitempty"`
	Detail      string  `json:"detail,omitempty"`
}

// EcomProductSummary aggregates a product's lifecycle during the segment.
type EcomProductSummary struct {
	PromotionID     string   `json:"promotion_id"`
	ProductID       string   `json:"product_id"`
	Index           int      `json:"index"`
	Title           string   `json:"title"`
	Cover           string   `json:"cover,omitempty"`
	DetailURL       string   `json:"detail_url,omitempty"`
	ShopID          int64    `json:"shop_id,omitempty"`
	FirstSeenSec    float64  `json:"first_seen_sec"`
	LastSeenSec     float64  `json:"last_seen_sec"`
	CurrentlyListed bool     `json:"currently_listed"`
	InStock         bool     `json:"in_stock"`
	PopupCount      int      `json:"popup_count,omitempty"`
	PopupTotalSec   float64  `json:"popup_total_sec,omitempty"`
	AddCount        int      `json:"add_count"`
	RemoveCount     int      `json:"remove_count,omitempty"`
	SellPoints      []string `json:"sell_points,omitempty"`
}

// EcomSidecar is persisted as <stem>_ecom.json alongside .ass, _heat.json and _guests.json.
type EcomSidecar struct {
	RoomID            string               `json:"room_id"`
	AuthorID          string               `json:"author_id,omitempty"`
	SecAuthorID       string               `json:"sec_author_id,omitempty"`
	SegmentStartAt    string               `json:"segment_start_at"`
	SegmentEndAt      string               `json:"segment_end_at"`
	CartOpenCount     int                  `json:"cart_open_count"`
	CartCloseCount    int                  `json:"cart_close_count"`
	PeakProductCount  int                  `json:"peak_product_count"`
	WSSEcomEventCount int                  `json:"wss_ecom_event_count"`
	BuyNoticeCount    int                  `json:"buy_notice_count"`
	Products          []EcomProductSummary `json:"products"`
	Events            []EcomEvent          `json:"events"`
}

func ecomRound1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

func ecomProductKey(p EcomProduct) string {
	if p.PromotionID != "" {
		return p.PromotionID
	}
	return p.ProductID
}

var (
	reHTMLRoomID           = regexp.MustCompile(`roomId\\?":\\?"(\d+)\\?"`)
	reHTMLAnchorBlock      = regexp.MustCompile(`anchor\\?":\{[^\}]{0,600}`)
	reHTMLIDStr            = regexp.MustCompile(`id_str\\?":\\?"(\d+)\\?"`)
	reHTMLSecUID           = regexp.MustCompile(`sec_uid\\?":\\?"([A-Za-z0-9_-]+)\\?"`)
	reHTMLRoomCartBlock    = regexp.MustCompile(`room_cart\\?":\{([^\}]{0,300})\}`)
	reHTMLContainCart      = regexp.MustCompile(`contain_cart\\?":(true|false)`)
	reHTMLCartTotal        = regexp.MustCompile(`(?:^|[,{])\\?"total\\?":(\d+)`)
	reHTMLOnlineDisplayVal = regexp.MustCompile(`display_long\\?":\\?"[^"\\]*在线观众[^"\\]*\\?",\\?"display_value\\?":(\d+)`)
	reHTMLUserCountStr     = regexp.MustCompile(`user_count_str\\?":\\?"([^"\\]+)\\?"`)
	reHTMLLikeCount        = regexp.MustCompile(`like_count\\?":(\d+)`)
)

func parseEcomRoomMetaFromHTML(body []byte) (*EcomRoomMeta, error) {
	var roomID string
	if m := reHTMLRoomID.FindSubmatch(body); len(m) >= 2 {
		roomID = string(m[1])
	} else if m2 := reRoomID2.FindSubmatch(body); len(m2) >= 2 {
		roomID = string(m2[1])
	}
	if roomID == "" || roomID == "0" {
		return nil, errors.New("room html missing roomId")
	}

	var authorID, secAuthorID string
	if block := reHTMLAnchorBlock.Find(body); len(block) > 0 {
		if m := reHTMLIDStr.FindSubmatch(block); len(m) >= 2 {
			authorID = string(m[1])
		}
		if m := reHTMLSecUID.FindSubmatch(block); len(m) >= 2 {
			secAuthorID = string(m[1])
		}
	}

	var containCart bool
	var cartTotal int
	if m := reHTMLRoomCartBlock.FindSubmatch(body); len(m) >= 2 {
		cartBlock := m[1]
		if cm := reHTMLContainCart.FindSubmatch(cartBlock); len(cm) >= 2 && string(cm[1]) == "true" {
			containCart = true
		}
		if tm := reHTMLCartTotal.FindSubmatch(cartBlock); len(tm) >= 2 {
			if v, err := strconv.Atoi(string(tm[1])); err == nil {
				cartTotal = v
			}
		}
	}

	var onlineCount int64
	if m := reHTMLOnlineDisplayVal.FindSubmatch(body); len(m) >= 2 {
		if v, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil && v > 0 {
			onlineCount = v
		}
	}
	var onlineCountStr string
	if matches := reHTMLUserCountStr.FindAllSubmatch(body, -1); len(matches) > 0 {
		last := string(matches[len(matches)-1][1])
		onlineCountStr = last
		if onlineCount == 0 {
			if v, err := strconv.ParseInt(last, 10, 64); err == nil && v > 0 {
				onlineCount = v
			}
		}
	}
	if onlineCount > 0 && onlineCountStr == "" {
		onlineCountStr = strconv.FormatInt(onlineCount, 10)
	}

	var likeCount int64
	for _, m := range reHTMLLikeCount.FindAllSubmatch(body, -1) {
		if len(m) >= 2 {
			if v, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil && v > likeCount {
				likeCount = v
			}
		}
	}

	return &EcomRoomMeta{
		RoomID:           roomID,
		AuthorID:         authorID,
		SecAuthorID:      secAuthorID,
		HasCommerceGoods: containCart || cartTotal > 0,
		CartTotal:        cartTotal,
		OnlineCount:      onlineCount,
		OnlineCountStr:   onlineCountStr,
		LikeCount:        likeCount,
	}, nil
}

func fetchEcomRoomMetaFromHTML(ctx context.Context, webRid, cookies string) (*EcomRoomMeta, error) {
	u := "https://live.douyin.com/" + webRid
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Cookie", strings.TrimSpace(cookies))

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("room html HTTP %d", resp.StatusCode)
	}
	return parseEcomRoomMetaFromHTML(body)
}

// FetchEcomRoomMeta fetches room_id, author_id, sec_author_id and cart status.
// Prefers SSR room HTML when cookies are present (web/enter may return empty 200),
// and falls back to web/enter otherwise.
func FetchEcomRoomMeta(ctx context.Context, webRid, cookies string) (*EcomRoomMeta, error) {
	if !isNumericRoomID(webRid) {
		return nil, fmt.Errorf("non-numeric web_rid: %q", webRid)
	}
	if strings.TrimSpace(cookies) != "" {
		if meta, err := fetchEcomRoomMetaFromHTML(ctx, webRid, cookies); err == nil && meta != nil {
			return meta, nil
		}
	}
	return fetchEcomRoomMetaFromWebEnter(ctx, webRid, cookies)
}

func fetchEcomRoomMetaFromWebEnter(ctx context.Context, webRid, cookies string) (*EcomRoomMeta, error) {

	cookieVal := strings.TrimSpace(cookies)
	ttwid := getTtwidFromCookies(cookieVal)
	if ttwid == "" {
		noopLogger := logrus.NewEntry(logrus.New())
		noopLogger.Logger.SetOutput(io.Discard)
		var err error
		ttwid, err = fetchTtwid(noopLogger)
		if err != nil {
			return nil, fmt.Errorf("fetch ttwid: %w", err)
		}
		if cookieVal != "" {
			cookieVal += "; ttwid=" + ttwid
		} else {
			cookieVal = "ttwid=" + ttwid
		}
	}
	if !strings.Contains(cookieVal, "__ac_nonce=") {
		cookieVal += "; __ac_nonce=0123456789abcdef01234"
	}

	u := fmt.Sprintf(
		"https://live.douyin.com/webcast/room/web/enter/?aid=6383&app_name=douyin_web&live_id=1&device_platform=web&language=zh-CN&enter_from=web_live&cookie_enabled=true&web_rid=%s",
		url.QueryEscape(webRid),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", "https://live.douyin.com/"+webRid)
	req.Header.Set("Cookie", cookieVal)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("web/enter HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		StatusCode int `json:"status_code"`
		Data       struct {
			Data []struct {
				IDStr            string `json:"id_str"`
				HasCommerceGoods bool   `json:"has_commerce_goods"`
				Owner            struct {
					IDStr  string `json:"id_str"`
					SecUID string `json:"sec_uid"`
				} `json:"owner"`
				RoomCart struct {
					ContainCart bool `json:"contain_cart"`
					Total       int  `json:"total"`
					ShowCart    int  `json:"show_cart"`
				} `json:"room_cart"`
			} `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode web/enter: %w", err)
	}
	if len(parsed.Data.Data) == 0 {
		return nil, fmt.Errorf("web/enter returned empty room list (status_code=%d)", parsed.StatusCode)
	}
	room := parsed.Data.Data[0]
	return &EcomRoomMeta{
		RoomID:           room.IDStr,
		AuthorID:         room.Owner.IDStr,
		SecAuthorID:      room.Owner.SecUID,
		HasCommerceGoods: room.HasCommerceGoods || room.RoomCart.ContainCart,
		CartTotal:        room.RoomCart.Total,
	}, nil
}

type rawPromotionItem struct {
	PromotionID string `json:"promotion_id"`
	ProductID   string `json:"product_id"`
	Index       int    `json:"index"`
	Title       string `json:"title"`
	Cover       string `json:"cover"`
	DetailURL   string `json:"detail_url"`
	ShopID      int64  `json:"shop_id"`
	InStock     bool   `json:"in_stock"`
	Status      int    `json:"status"`
	ExplainType int    `json:"explain_type"`
	SellPoint   struct {
		Data []struct {
			Content string `json:"content"`
		} `json:"data"`
	} `json:"sell_point_data"`
}

func (r *rawPromotionItem) toProduct() EcomProduct {
	var sellPoints []string
	for _, sp := range r.SellPoint.Data {
		c := strings.TrimSpace(sp.Content)
		if c == "" {
			continue
		}
		sellPoints = append(sellPoints, c)
		if len(sellPoints) >= maxEcomSellPoints {
			break
		}
	}
	return EcomProduct{
		PromotionID: r.PromotionID,
		ProductID:   r.ProductID,
		Index:       r.Index,
		Title:       r.Title,
		Cover:       r.Cover,
		DetailURL:   r.DetailURL,
		ShopID:      r.ShopID,
		InStock:     r.InStock,
		Status:      r.Status,
		ExplainType: r.ExplainType,
		SellPoints:  sellPoints,
	}
}

// FetchEcomPromotions retrieves the full shopping cart list and current popup product.
func FetchEcomPromotions(ctx context.Context, meta *EcomRoomMeta, webRid, cookies string) (*EcomSnapshot, error) {
	if strings.TrimSpace(cookies) == "" {
		return nil, ErrEcomAuthRequired
	}
	if meta == nil || meta.RoomID == "" || meta.AuthorID == "" {
		return nil, fmt.Errorf("missing ecom room meta")
	}

	client := &http.Client{Timeout: 10 * time.Second}
	seen := make(map[string]struct{})
	snap := &EcomSnapshot{
		FetchedAt: time.Now(),
	}

	offset := 0
	for page := 0; page < maxEcomPages; page++ {
		q := url.Values{}
		q.Set("room_id", meta.RoomID)
		q.Set("author_id", meta.AuthorID)
		q.Set("sec_author_id", meta.SecAuthorID)
		q.Set("offset", fmt.Sprintf("%d", offset))
		q.Set("limit", fmt.Sprintf("%d", ecomPageLimit))
		q.Set("aid", "6383")

		ep := "https://live.douyin.com/live/promotions/page/?" + q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Referer", "https://live.douyin.com/"+webRid)
		req.Header.Set("Cookie", cookies)

		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("promotions/page HTTP %d", resp.StatusCode)
		}

		var parsed struct {
			Code         any                `json:"code"`
			Msg          string             `json:"msg"`
			StatusCode   int                `json:"status_code"`
			Total        int                `json:"total"`
			NextOffset   int                `json:"next_offset"`
			TopPromotion *rawPromotionItem  `json:"top_promotion"`
			Promotions   []rawPromotionItem `json:"promotions"`
		}
		trimmed := strings.TrimSpace(string(body))
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil, fmt.Errorf("decode promotions/page: %w", err)
		}
		if codeStr := fmt.Sprintf("%v", parsed.Code); codeStr == "10001010A" {
			return nil, fmt.Errorf("%w: %s", ErrEcomAuthRequired, parsed.Msg)
		}

		if page == 0 {
			snap.Total = parsed.Total
			if parsed.TopPromotion != nil && (parsed.TopPromotion.PromotionID != "" || parsed.TopPromotion.ProductID != "") {
				tp := parsed.TopPromotion.toProduct()
				snap.TopPromotion = &tp
			}
		}

		for i := range parsed.Promotions {
			p := parsed.Promotions[i].toProduct()
			k := ecomProductKey(p)
			if k == "" {
				continue
			}
			if _, exists := seen[k]; exists {
				continue
			}
			seen[k] = struct{}{}
			snap.Products = append(snap.Products, p)
		}

		if parsed.NextOffset <= 0 || parsed.NextOffset == offset || len(parsed.Promotions) == 0 {
			break
		}
		offset = parsed.NextOffset
	}

	if snap.Total == 0 && len(snap.Products) > 0 {
		snap.Total = len(snap.Products)
	}
	snap.HasCart = snap.Total > 0 || len(snap.Products) > 0 || snap.TopPromotion != nil
	return snap, nil
}

// IsEcomWSSMethod reports whether a Douyin WebSocket message method carries e-commerce data.
func IsEcomWSSMethod(method string) bool {
	if method == "WebcastLiveShoppingMessage" || method == "WebcastLiveEcomGeneralMessage" {
		return true
	}
	lower := strings.ToLower(method)
	return strings.Contains(lower, "shopping") ||
		strings.Contains(lower, "ecom") ||
		strings.Contains(lower, "product") ||
		strings.Contains(lower, "commerce") ||
		strings.Contains(lower, "promotion")
}

// ExtractEcomWSSSummary decodes printable UTF-8 strings from an unknown protobuf e-commerce payload.
func ExtractEcomWSSSummary(method string, payload []byte) (summary string, isBuyNotice bool) {
	var strs []string
	walkProtoStrings(payload, 0, &strs)

	buyKeywords := []string{"正在去买", "刚刚购买", "已下单", "刚刚下单", "抢购了", "已抢"}
	for _, s := range strs {
		for _, kw := range buyKeywords {
			if strings.Contains(s, kw) {
				isBuyNotice = true
				break
			}
		}
		if isBuyNotice {
			break
		}
	}

	if len(strs) == 0 {
		return fmt.Sprintf("%s (len=%d)", method, len(payload)), isBuyNotice
	}
	return fmt.Sprintf("%s: %s", method, strings.Join(strs, " | ")), isBuyNotice
}

func walkProtoStrings(b []byte, depth int, out *[]string) {
	if depth > 5 || len(*out) >= 12 {
		return
	}
	for len(b) > 0 && len(*out) < 12 {
		_, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return
		}
		b = b[n:]
		switch typ {
		case protowire.VarintType:
			_, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return
			}
			b = b[m:]
		case protowire.Fixed32Type:
			_, m := protowire.ConsumeFixed32(b)
			if m < 0 {
				return
			}
			b = b[m:]
		case protowire.Fixed64Type:
			_, m := protowire.ConsumeFixed64(b)
			if m < 0 {
				return
			}
			b = b[m:]
		case protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return
			}
			b = b[m:]
			if isEcomPrintableUTF8(v) {
				s := strings.TrimSpace(string(v))
				if s != "" {
					runes := []rune(s)
					if len(runes) > 80 {
						s = string(runes[:80]) + "..."
					}
					*out = append(*out, s)
				}
			} else {
				walkProtoStrings(v, depth+1, out)
			}
		default:
			return
		}
	}
}

func isEcomPrintableUTF8(b []byte) bool {
	if len(b) == 0 || !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if r == utf8.RuneError || (r < 0x20 && r != '\n' && r != '\t') {
			return false
		}
	}
	return true
}

// EcomTracker maintains state transitions for Douyin shopping cart, products, popups, and WSS events.
type EcomTracker struct {
	mu                sync.Mutex
	startAt           time.Time
	roomID            string
	authorID          string
	secAuthorID       string
	cartOpen          bool
	cartOpenCount     int
	cartCloseCount    int
	peakProductCount  int
	wssEcomEventCount int
	wssEventsSaved    int
	buyNoticeCount    int
	activePopupKey    string
	activePopupStart  float64
	activePopupTitle  string
	activePopupIndex  int
	activePopupPID    string
	products          map[string]*EcomProductSummary
	events            []EcomEvent
}

// NewEcomTracker creates a new tracker anchored to a recording segment start time.
func NewEcomTracker(startAt time.Time, roomID string) *EcomTracker {
	return &EcomTracker{
		startAt:  startAt,
		roomID:   roomID,
		products: make(map[string]*EcomProductSummary),
	}
}

// SetRoomMeta stores resolved Douyin room/author IDs.
func (t *EcomTracker) SetRoomMeta(meta *EcomRoomMeta) {
	if meta == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if meta.RoomID != "" {
		t.roomID = meta.RoomID
	}
	if meta.AuthorID != "" {
		t.authorID = meta.AuthorID
	}
	if meta.SecAuthorID != "" {
		t.secAuthorID = meta.SecAuthorID
	}
}

func (t *EcomTracker) relSec(now time.Time) float64 {
	if t.startAt.IsZero() {
		return 0
	}
	sec := ecomRound1(now.Sub(t.startAt).Seconds())
	if sec < 0 {
		return 0
	}
	return sec
}

// ApplySnapshot updates cart/product/popup state and records transition events.
func (t *EcomTracker) ApplySnapshot(now time.Time, snap *EcomSnapshot) {
	if snap == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	rel := t.relSec(now)
	ts := now.Format(time.RFC3339)

	prevOpen := t.cartOpen
	currOpen := snap.HasCart

	if !prevOpen && currOpen {
		t.cartOpen = true
		t.cartOpenCount++
		count := len(snap.Products)
		if count == 0 {
			count = snap.Total
		}
		t.events = append(t.events, EcomEvent{
			Time:    ts,
			TimeSec: rel,
			Type:    "cart_open",
			Detail:  fmt.Sprintf("开启小黄车（%d件）", count),
		})
	} else if prevOpen && !currOpen {
		t.cartOpen = false
		t.cartCloseCount++
		t.closeActivePopupLocked(rel)
		for _, p := range t.products {
			if p.CurrentlyListed {
				p.CurrentlyListed = false
				p.RemoveCount++
				p.LastSeenSec = rel
			}
		}
		t.events = append(t.events, EcomEvent{
			Time:    ts,
			TimeSec: rel,
			Type:    "cart_close",
			Detail:  "关闭小黄车",
		})
		return
	}

	if !currOpen {
		return
	}

	currCount := len(snap.Products)
	if snap.Total > currCount {
		currCount = snap.Total
	}
	if currCount > t.peakProductCount {
		t.peakProductCount = currCount
	}

	currMap := make(map[string]EcomProduct, len(snap.Products))
	for _, p := range snap.Products {
		k := ecomProductKey(p)
		if k == "" {
			continue
		}
		currMap[k] = p
		existing, ok := t.products[k]
		if !ok {
			t.products[k] = &EcomProductSummary{
				PromotionID:     p.PromotionID,
				ProductID:       p.ProductID,
				Index:           p.Index,
				Title:           p.Title,
				Cover:           p.Cover,
				DetailURL:       p.DetailURL,
				ShopID:          p.ShopID,
				FirstSeenSec:    rel,
				LastSeenSec:     rel,
				CurrentlyListed: true,
				InStock:         p.InStock,
				AddCount:        1,
				SellPoints:      append([]string(nil), p.SellPoints...),
			}
			// Avoid spamming product_add when the cart first opens with its initial snapshot.
			if prevOpen {
				t.events = append(t.events, EcomEvent{
					Time:        ts,
					TimeSec:     rel,
					Type:        "product_add",
					PromotionID: p.PromotionID,
					ProductID:   p.ProductID,
					Index:       p.Index,
					Title:       p.Title,
					Detail:      fmt.Sprintf("上架 #%d", p.Index),
				})
			}
			continue
		}

		// Re-listed after being removed earlier in the same segment.
		if !existing.CurrentlyListed {
			existing.CurrentlyListed = true
			existing.AddCount++
			t.events = append(t.events, EcomEvent{
				Time:        ts,
				TimeSec:     rel,
				Type:        "product_add",
				PromotionID: p.PromotionID,
				ProductID:   p.ProductID,
				Index:       p.Index,
				Title:       p.Title,
				Detail:      fmt.Sprintf("重新上架 #%d", p.Index),
			})
		} else if existing.InStock != p.InStock {
			detail := "售罄"
			if p.InStock {
				detail = "恢复库存"
			}
			t.events = append(t.events, EcomEvent{
				Time:        ts,
				TimeSec:     rel,
				Type:        "stock_change",
				PromotionID: p.PromotionID,
				ProductID:   p.ProductID,
				Index:       p.Index,
				Title:       p.Title,
				Detail:      detail,
			})
		}

		existing.Index = p.Index
		existing.Title = p.Title
		existing.Cover = p.Cover
		existing.DetailURL = p.DetailURL
		existing.ShopID = p.ShopID
		existing.InStock = p.InStock
		existing.LastSeenSec = rel
		if len(p.SellPoints) > 0 {
			existing.SellPoints = append([]string(nil), p.SellPoints...)
		}
	}

	// Detect individual products removed while cart remains open.
	for k, existing := range t.products {
		if existing.CurrentlyListed {
			if _, stillPresent := currMap[k]; !stillPresent {
				existing.CurrentlyListed = false
				existing.RemoveCount++
				existing.LastSeenSec = rel
				t.events = append(t.events, EcomEvent{
					Time:        ts,
					TimeSec:     rel,
					Type:        "product_remove",
					PromotionID: existing.PromotionID,
					ProductID:   existing.ProductID,
					Index:       existing.Index,
					Title:       existing.Title,
					Detail:      fmt.Sprintf("下架 #%d", existing.Index),
				})
			}
		}
	}

	// Track top_promotion (popup / 讲解中) transitions.
	newPopupKey := ""
	if snap.TopPromotion != nil {
		newPopupKey = ecomProductKey(*snap.TopPromotion)
	}
	if newPopupKey != t.activePopupKey {
		t.closeActivePopupLocked(rel)
		if newPopupKey != "" && snap.TopPromotion != nil {
			tp := *snap.TopPromotion
			t.activePopupKey = newPopupKey
			t.activePopupStart = rel
			t.activePopupTitle = tp.Title
			t.activePopupIndex = tp.Index
			t.activePopupPID = tp.ProductID

			summary, ok := t.products[newPopupKey]
			if !ok {
				summary = &EcomProductSummary{
					PromotionID:     tp.PromotionID,
					ProductID:       tp.ProductID,
					Index:           tp.Index,
					Title:           tp.Title,
					Cover:           tp.Cover,
					DetailURL:       tp.DetailURL,
					ShopID:          tp.ShopID,
					FirstSeenSec:    rel,
					LastSeenSec:     rel,
					CurrentlyListed: true,
					InStock:         tp.InStock,
					AddCount:        1,
					SellPoints:      append([]string(nil), tp.SellPoints...),
				}
				t.products[newPopupKey] = summary
			}
			summary.PopupCount++
			t.events = append(t.events, EcomEvent{
				Time:        ts,
				TimeSec:     rel,
				Type:        "popup_change",
				PromotionID: tp.PromotionID,
				ProductID:   tp.ProductID,
				Index:       tp.Index,
				Title:       tp.Title,
				Detail:      fmt.Sprintf("弹窗讲解 #%d", tp.Index),
			})
		} else {
			t.events = append(t.events, EcomEvent{
				Time:    ts,
				TimeSec: rel,
				Type:    "popup_change",
				Detail:  "关闭弹窗",
			})
		}
	}
}

func (t *EcomTracker) closeActivePopupLocked(rel float64) {
	if t.activePopupKey == "" {
		return
	}
	if dur := rel - t.activePopupStart; dur > 0 {
		if p, ok := t.products[t.activePopupKey]; ok {
			p.PopupTotalSec = ecomRound1(p.PopupTotalSec + dur)
		}
	}
	t.activePopupKey = ""
	t.activePopupStart = 0
	t.activePopupTitle = ""
	t.activePopupIndex = 0
	t.activePopupPID = ""
}

// RecordWSSEvent captures a real-time Douyin e-commerce WebSocket event.
// Returns true to signal the monitor to perform a debounced HTTP snapshot refresh.
func (t *EcomTracker) RecordWSSEvent(now time.Time, method string, payload []byte) bool {
	summary, isBuyNotice := ExtractEcomWSSSummary(method, payload)
	rel := t.relSec(now)
	ts := now.Format(time.RFC3339)

	t.mu.Lock()
	defer t.mu.Unlock()
	t.wssEcomEventCount++
	if isBuyNotice {
		t.buyNoticeCount++
	}
	if t.wssEventsSaved < maxEcomWSSEventsSaved {
		t.wssEventsSaved++
		t.events = append(t.events, EcomEvent{
			Time:    ts,
			TimeSec: rel,
			Type:    "wss_ecom",
			Detail:  summary,
		})
	}
	return true
}

// BuildSidecar finalizes open popup durations and returns the sidecar payload,
// or nil if no e-commerce activity occurred during the segment.
func (t *EcomTracker) BuildSidecar(endAt time.Time) *EcomSidecar {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.cartOpenCount == 0 && len(t.products) == 0 && t.wssEcomEventCount == 0 {
		return nil
	}

	endSec := t.relSec(endAt)
	t.closeActivePopupLocked(endSec)

	products := make([]EcomProductSummary, 0, len(t.products))
	for _, p := range t.products {
		products = append(products, *p)
	}
	sort.Slice(products, func(i, j int) bool {
		if products[i].Index != products[j].Index {
			return products[i].Index < products[j].Index
		}
		return products[i].FirstSeenSec < products[j].FirstSeenSec
	})

	events := make([]EcomEvent, len(t.events))
	copy(events, t.events)

	return &EcomSidecar{
		RoomID:            t.roomID,
		AuthorID:          t.authorID,
		SecAuthorID:       t.secAuthorID,
		SegmentStartAt:    t.startAt.Format(time.RFC3339),
		SegmentEndAt:      endAt.Format(time.RFC3339),
		CartOpenCount:     t.cartOpenCount,
		CartCloseCount:    t.cartCloseCount,
		PeakProductCount:  t.peakProductCount,
		WSSEcomEventCount: t.wssEcomEventCount,
		BuyNoticeCount:    t.buyNoticeCount,
		Products:          products,
		Events:            events,
	}
}
