package servers

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/bililive-go/bililive-go/src/instance"
	"github.com/bililive-go/bililive-go/src/live"
	dmdouyin "github.com/bililive-go/bililive-go/src/recorders/danmaku/douyin"
	"github.com/bililive-go/bililive-go/src/types"
)

const (
	ecomStatusCacheTTL   = 30 * time.Second
	ecomProbeRoomTimeout = 12 * time.Second
	ecomMaxSampleTitles  = 4
)

// EcomLiveStatus summarizes current and last-seen Douyin shopping cart (小黄车) state for a room.
type EcomLiveStatus struct {
	LiveID           string   `json:"live_id"`
	Active           bool     `json:"active"`
	Total            int      `json:"total"`
	TopIndex         int      `json:"top_index,omitempty"`
	TopTitle         string   `json:"top_title,omitempty"`
	TopSellPoint     string   `json:"top_sell_point,omitempty"`
	SampleTitles     []string `json:"sample_titles,omitempty"`
	UpdatedAt        string   `json:"updated_at"`
	LastSeenAt       string   `json:"last_seen_at,omitempty"`
	LastTotal        int      `json:"last_total,omitempty"`
	LastTopIndex     int      `json:"last_top_index,omitempty"`
	LastTopTitle     string   `json:"last_top_title,omitempty"`
	LastSellPoint    string   `json:"last_sell_point,omitempty"`
	LastSampleTitles []string `json:"last_sample_titles,omitempty"`
	OnlineCount      int64    `json:"online_count,omitempty"`
	OnlineCountStr   string   `json:"online_count_str,omitempty"`
	LikeCount        int64    `json:"like_count,omitempty"`
}

// EcomProductsResponse returns the full product list cached/probed for a single Douyin room.
type EcomProductsResponse struct {
	LiveID     string                 `json:"live_id"`
	Active     bool                   `json:"active"`
	Total      int                    `json:"total"`
	UpdatedAt  string                 `json:"updated_at"`
	LastSeenAt string                 `json:"last_seen_at,omitempty"`
	TopIndex   int                    `json:"top_index,omitempty"`
	TopTitle   string                 `json:"top_title,omitempty"`
	Products   []dmdouyin.EcomProduct `json:"products"`
}

type ecomStatusCacheEntry struct {
	status    EcomLiveStatus
	products  []dmdouyin.EcomProduct
	fetchedAt time.Time
}

var (
	ecomStatusCacheMu sync.RWMutex
	ecomStatusCache   = make(map[types.LiveID]ecomStatusCacheEntry)
)

func getLivesEcomStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inst := instance.GetInstance(ctx)
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"

	type probeTarget struct {
		liveObj      live.Live
		liveID       types.LiveID
		webRid       string
		cookie       string
		prev         EcomLiveStatus
		prevProducts []dmdouyin.EcomProduct
		hasPrev      bool
	}

	result := make(map[string]EcomLiveStatus)
	var toProbe []probeTarget
	now := time.Now()

	inst.Lives.Range(func(liveID types.LiveID, l live.Live) bool {
		if l == nil {
			return true
		}
		if l.GetPlatformCNName() != "抖音" {
			return true
		}
		info := parseInfo(ctx, l)

		ecomStatusCacheMu.RLock()
		entry, hasEntry := ecomStatusCache[liveID]
		ecomStatusCacheMu.RUnlock()

		if info == nil || !info.Status {
			st := EcomLiveStatus{
				LiveID:    string(liveID),
				Active:    false,
				Total:     0,
				UpdatedAt: now.Format(time.RFC3339),
			}
			if hasEntry {
				st.LastSeenAt = entry.status.LastSeenAt
				st.LastTotal = entry.status.LastTotal
				st.LastTopIndex = entry.status.LastTopIndex
				st.LastTopTitle = entry.status.LastTopTitle
				st.LastSellPoint = entry.status.LastSellPoint
				st.LastSampleTitles = entry.status.LastSampleTitles
				if st.LastSeenAt != "" {
					result[string(liveID)] = st
				}
			}
			return true
		}

		if hasEntry && !force && now.Sub(entry.fetchedAt) < ecomStatusCacheTTL {
			result[string(liveID)] = entry.status
			return true
		}

		webRid := extractDanmakuRoomID(l, "抖音")
		if webRid == "" {
			if hasEntry {
				result[string(liveID)] = entry.status
			}
			return true
		}

		toProbe = append(toProbe, probeTarget{
			liveObj:      l,
			liveID:       liveID,
			webRid:       webRid,
			cookie:       extractLiveCookies(l),
			prev:         entry.status,
			prevProducts: entry.products,
			hasPrev:      hasEntry,
		})
		return true
	})

	if len(toProbe) > 0 {
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)

		for _, t := range toProbe {
			wg.Add(1)
			go func(target probeTarget) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				probeCtx, cancel := context.WithTimeout(ctx, ecomProbeRoomTimeout)
				defer cancel()

				st, products := probeSingleDouyinEcom(probeCtx, target.liveID, target.webRid, target.cookie, target.prev, target.prevProducts, target.hasPrev)

				ecomStatusCacheMu.Lock()
				ecomStatusCache[target.liveID] = ecomStatusCacheEntry{
					status:    st,
					products:  products,
					fetchedAt: time.Now(),
				}
				ecomStatusCacheMu.Unlock()

				mu.Lock()
				result[string(target.liveID)] = st
				mu.Unlock()
			}(t)
		}
		wg.Wait()
	}

	writeJSON(w, result)
}

func getLiveEcomProducts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	inst := instance.GetInstance(ctx)
	id := types.LiveID(mux.Vars(r)["id"])
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	now := time.Now()

	ecomStatusCacheMu.RLock()
	entry, hasEntry := ecomStatusCache[id]
	ecomStatusCacheMu.RUnlock()

	if !force && hasEntry && now.Sub(entry.fetchedAt) < ecomStatusCacheTTL && len(entry.products) > 0 {
		writeJSON(w, EcomProductsResponse{
			LiveID:     string(id),
			Active:     entry.status.Active,
			Total:      entry.status.Total,
			UpdatedAt:  entry.status.UpdatedAt,
			LastSeenAt: entry.status.LastSeenAt,
			TopIndex:   entry.status.TopIndex,
			TopTitle:   entry.status.TopTitle,
			Products:   entry.products,
		})
		return
	}

	resp := EcomProductsResponse{
		LiveID:    string(id),
		Active:    false,
		Total:     0,
		UpdatedAt: now.Format(time.RFC3339),
		Products:  []dmdouyin.EcomProduct{},
	}

	if l, ok := inst.Lives.Get(id); ok && l != nil && l.GetPlatformCNName() == "抖音" {
		if info := parseInfo(ctx, l); info != nil && info.Status {
			webRid := extractDanmakuRoomID(l, "抖音")
			if webRid != "" {
				probeCtx, cancel := context.WithTimeout(ctx, ecomProbeRoomTimeout)
				defer cancel()

				st, products := probeSingleDouyinEcom(probeCtx, id, webRid, extractLiveCookies(l), entry.status, entry.products, hasEntry)
				ecomStatusCacheMu.Lock()
				ecomStatusCache[id] = ecomStatusCacheEntry{
					status:    st,
					products:  products,
					fetchedAt: time.Now(),
				}
				ecomStatusCacheMu.Unlock()

				if products == nil {
					products = []dmdouyin.EcomProduct{}
				}
				resp = EcomProductsResponse{
					LiveID:     string(id),
					Active:     st.Active,
					Total:      st.Total,
					UpdatedAt:  st.UpdatedAt,
					LastSeenAt: st.LastSeenAt,
					TopIndex:   st.TopIndex,
					TopTitle:   st.TopTitle,
					Products:   products,
				}
				writeJSON(w, resp)
				return
			}
		}
	}

	if hasEntry {
		products := entry.products
		if products == nil {
			products = []dmdouyin.EcomProduct{}
		}
		resp.Active = false
		resp.Total = entry.status.LastTotal
		resp.LastSeenAt = entry.status.LastSeenAt
		resp.TopIndex = entry.status.LastTopIndex
		resp.TopTitle = entry.status.LastTopTitle
		resp.Products = products
	}

	writeJSON(w, resp)
}

func probeSingleDouyinEcom(ctx context.Context, liveID types.LiveID, webRid, cookie string, prev EcomLiveStatus, prevProducts []dmdouyin.EcomProduct, hasPrev bool) (EcomLiveStatus, []dmdouyin.EcomProduct) {
	nowStr := time.Now().Format(time.RFC3339)
	st := EcomLiveStatus{
		LiveID:    string(liveID),
		Active:    false,
		Total:     0,
		UpdatedAt: nowStr,
	}
	if hasPrev {
		st.LastSeenAt = prev.LastSeenAt
		st.LastTotal = prev.LastTotal
		st.LastTopIndex = prev.LastTopIndex
		st.LastTopTitle = prev.LastTopTitle
		st.LastSellPoint = prev.LastSellPoint
		st.LastSampleTitles = prev.LastSampleTitles
	}
	products := prevProducts

	meta, err := dmdouyin.FetchEcomRoomMeta(ctx, webRid, cookie)
	if err != nil || meta == nil {
		return st, products
	}
	st.OnlineCount = meta.OnlineCount
	st.OnlineCountStr = meta.OnlineCountStr
	st.LikeCount = meta.LikeCount
	if !meta.HasCommerceGoods && meta.CartTotal <= 0 {
		return st, products
	}

	st.Active = true
	st.Total = meta.CartTotal
	st.LastSeenAt = nowStr
	st.LastTotal = meta.CartTotal

	if cookie != "" {
		if snap, err := dmdouyin.FetchEcomPromotions(ctx, meta, webRid, cookie); err == nil && snap != nil {
			if snap.Total > 0 {
				st.Total = snap.Total
			} else if len(snap.Products) > 0 {
				st.Total = len(snap.Products)
			}
			st.LastTotal = st.Total

			if len(snap.Products) > 0 {
				products = snap.Products
			}

			if snap.TopPromotion != nil {
				st.TopIndex = snap.TopPromotion.Index
				st.TopTitle = snap.TopPromotion.Title
				if len(snap.TopPromotion.SellPoints) > 0 {
					st.TopSellPoint = snap.TopPromotion.SellPoints[0]
				}
				st.LastTopIndex = st.TopIndex
				st.LastTopTitle = st.TopTitle
				st.LastSellPoint = st.TopSellPoint
			}

			var samples []string
			for _, p := range snap.Products {
				if p.Title == "" {
					continue
				}
				samples = append(samples, fmt.Sprintf("#%d %s", p.Index, p.Title))
				if len(samples) >= ecomMaxSampleTitles {
					break
				}
			}
			if len(samples) > 0 {
				st.SampleTitles = samples
				st.LastSampleTitles = samples
			}
		}
	}

	return st, products
}
