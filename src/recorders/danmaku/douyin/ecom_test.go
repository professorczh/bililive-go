package douyin

import (
	"testing"
	"time"
)

func TestEcomTrackerLifecycle(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	tr := NewEcomTracker(t0, "7723549867217275682")
	tr.SetRoomMeta(&EcomRoomMeta{
		RoomID:      "7723549867217275682",
		AuthorID:    "77559440877",
		SecAuthorID: "MS4wLjABAAAAtest",
	})

	// Initial empty cart -> should not emit any event or sidecar yet
	tr.ApplySnapshot(t0.Add(10*time.Second), &EcomSnapshot{HasCart: false, Total: 0})
	if sidecar := tr.BuildSidecar(t0.Add(15 * time.Second)); sidecar != nil {
		t.Fatalf("expected nil sidecar for empty cart, got %+v", sidecar)
	}

	p1 := EcomProduct{PromotionID: "p1", ProductID: "prod1", Index: 1, Title: "盐焗鸡翅", InStock: true}
	p2 := EcomProduct{PromotionID: "p2", ProductID: "prod2", Index: 2, Title: "精品耙耙柑", InStock: true}
	p3 := EcomProduct{PromotionID: "p3", ProductID: "prod3", Index: 3, Title: "黄油蛋卷", InStock: true}

	// Mid-stream cart open with p1, p2 and popup on p1
	tr.ApplySnapshot(t0.Add(60*time.Second), &EcomSnapshot{
		HasCart:      true,
		Total:        2,
		TopPromotion: &p1,
		Products:     []EcomProduct{p1, p2},
	})

	// Add p3, switch popup to p2, p1 goes out of stock
	p1OOS := p1
	p1OOS.InStock = false
	tr.ApplySnapshot(t0.Add(120*time.Second), &EcomSnapshot{
		HasCart:      true,
		Total:        3,
		TopPromotion: &p2,
		Products:     []EcomProduct{p1OOS, p2, p3},
	})

	// Remove p3 while cart stays open
	tr.ApplySnapshot(t0.Add(180*time.Second), &EcomSnapshot{
		HasCart:      true,
		Total:        2,
		TopPromotion: &p2,
		Products:     []EcomProduct{p1OOS, p2},
	})

	// Cart closes
	tr.ApplySnapshot(t0.Add(240*time.Second), &EcomSnapshot{
		HasCart: false,
		Total:   0,
	})

	// Cart re-opens with p2
	tr.ApplySnapshot(t0.Add(300*time.Second), &EcomSnapshot{
		HasCart:      true,
		Total:        1,
		TopPromotion: &p2,
		Products:     []EcomProduct{p2},
	})

	sidecar := tr.BuildSidecar(t0.Add(360 * time.Second))
	if sidecar == nil {
		t.Fatal("expected non-nil sidecar")
	}
	if sidecar.CartOpenCount != 2 {
		t.Fatalf("expected CartOpenCount=2, got %d", sidecar.CartOpenCount)
	}
	if sidecar.CartCloseCount != 1 {
		t.Fatalf("expected CartCloseCount=1, got %d", sidecar.CartCloseCount)
	}
	if sidecar.PeakProductCount != 3 {
		t.Fatalf("expected PeakProductCount=3, got %d", sidecar.PeakProductCount)
	}
	if len(sidecar.Products) != 3 {
		t.Fatalf("expected 3 products, got %d", len(sidecar.Products))
	}

	byID := map[string]EcomProductSummary{}
	for _, p := range sidecar.Products {
		byID[p.PromotionID] = p
	}
	if byID["p1"].PopupCount != 1 || byID["p1"].PopupTotalSec != 60 {
		t.Fatalf("unexpected p1 popup stats: %+v", byID["p1"])
	}
	if byID["p1"].InStock {
		t.Fatalf("expected p1 InStock=false")
	}
	// p2 popup ran 120..240 (120s) + 300..360 (60s) = 180s
	if byID["p2"].PopupCount != 2 || byID["p2"].PopupTotalSec != 180 {
		t.Fatalf("unexpected p2 popup stats: %+v", byID["p2"])
	}
	if byID["p2"].AddCount != 2 || byID["p2"].RemoveCount != 1 || !byID["p2"].CurrentlyListed {
		t.Fatalf("unexpected p2 list counts: %+v", byID["p2"])
	}
	if byID["p3"].CurrentlyListed || byID["p3"].RemoveCount != 1 {
		t.Fatalf("unexpected p3 list counts: %+v", byID["p3"])
	}

	// Verify event types recorded
	typeCounts := map[string]int{}
	for _, ev := range sidecar.Events {
		typeCounts[ev.Type]++
	}
	if typeCounts["cart_open"] != 2 || typeCounts["cart_close"] != 1 || typeCounts["stock_change"] != 1 || typeCounts["product_remove"] != 1 || typeCounts["popup_change"] != 3 {
		t.Fatalf("unexpected event type counts: %+v", typeCounts)
	}
}

func TestEcomTrackerNonCommerceRoom(t *testing.T) {
	t0 := time.Now()
	tr := NewEcomTracker(t0, "123456")
	if tr.BuildSidecar(t0.Add(time.Minute)) != nil {
		t.Fatal("expected nil sidecar when no e-commerce activity occurred")
	}
}

func TestExtractEcomWSSSummary(t *testing.T) {
	payload := append([]byte{}, pbStr(1, "用户A")...)
	payload = append(payload, pbStr(2, "张三正在去买小黄鸭蛋卷")...)

	summary, isBuy := ExtractEcomWSSSummary("WebcastLiveEcomGeneralMessage", payload)
	if !isBuy {
		t.Fatalf("expected isBuy=true, got false (summary=%q)", summary)
	}
	if summary == "" {
		t.Fatal("expected non-empty summary")
	}
}
