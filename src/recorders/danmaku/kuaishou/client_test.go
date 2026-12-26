package kuaishou

import (
	"bytes"
	"compress/gzip"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestEncodeEnterRoomAndHeartbeat(t *testing.T) {
	enter := encodeEnterRoomMessage("tok123", "stream456", "page789")
	pt, comp, payload, err := decodeSocketMessage(enter)
	if err != nil {
		t.Fatalf("decodeSocketMessage(enter) error: %v", err)
	}
	if pt != payloadTypeCSEnterRoom || comp != compressionNone {
		t.Fatalf("unexpected header: pt=%d comp=%d", pt, comp)
	}

	var gotToken, gotStream, gotPage string
	for len(payload) > 0 {
		num, wt, n := protowire.ConsumeTag(payload)
		if n < 0 {
			t.Fatalf("ConsumeTag error: %d", n)
		}
		payload = payload[n:]
		if wt == protowire.BytesType {
			b, bn := protowire.ConsumeBytes(payload)
			if bn < 0 {
				t.Fatalf("ConsumeBytes error: %d", bn)
			}
			payload = payload[bn:]
			switch num {
			case 1:
				gotToken = string(b)
			case 2:
				gotStream = string(b)
			case 5:
				gotPage = string(b)
			}
		} else {
			sn := protowire.ConsumeFieldValue(num, wt, payload)
			if sn < 0 {
				t.Fatalf("ConsumeFieldValue error: %d", sn)
			}
			payload = payload[sn:]
		}
	}
	if gotToken != "tok123" || gotStream != "stream456" || gotPage != "page789" {
		t.Fatalf("unexpected enter payload: token=%q stream=%q page=%q", gotToken, gotStream, gotPage)
	}

	hb := encodeHeartbeatMessage(1700000000000)
	hpt, hcomp, hpayload, err := decodeSocketMessage(hb)
	if err != nil {
		t.Fatalf("decodeSocketMessage(hb) error: %v", err)
	}
	if hpt != payloadTypeCSHeartbeat || hcomp != compressionNone {
		t.Fatalf("unexpected hb header: pt=%d comp=%d", hpt, hcomp)
	}
	num, wt, n := protowire.ConsumeTag(hpayload)
	if n < 0 || num != 1 || wt != protowire.VarintType {
		t.Fatalf("unexpected hb field: num=%d wt=%d n=%d", num, wt, n)
	}
	ts, vn := protowire.ConsumeVarint(hpayload[n:])
	if vn < 0 || ts != 1700000000000 {
		t.Fatalf("unexpected hb timestamp: %d", ts)
	}
}

func TestDecodeFeedPushGzip(t *testing.T) {
	var userPB []byte
	userPB = protowire.AppendTag(userPB, 2, protowire.BytesType)
	userPB = protowire.AppendString(userPB, "老铁测试")

	var commentPB []byte
	commentPB = protowire.AppendTag(commentPB, 2, protowire.BytesType)
	commentPB = protowire.AppendBytes(commentPB, userPB)
	commentPB = protowire.AppendTag(commentPB, 3, protowire.BytesType)
	commentPB = protowire.AppendString(commentPB, "小连牛逼！")

	var giftPB []byte
	giftPB = protowire.AppendTag(giftPB, 2, protowire.BytesType)
	giftPB = protowire.AppendBytes(giftPB, userPB)
	giftPB = protowire.AppendTag(giftPB, 4, protowire.VarintType)
	giftPB = protowire.AppendVarint(giftPB, 1024)
	giftPB = protowire.AppendTag(giftPB, 10, protowire.VarintType)
	giftPB = protowire.AppendVarint(giftPB, 3)

	var feedPB []byte
	feedPB = protowire.AppendTag(feedPB, 5, protowire.BytesType)
	feedPB = protowire.AppendBytes(feedPB, commentPB)
	feedPB = protowire.AppendTag(feedPB, 9, protowire.BytesType)
	feedPB = protowire.AppendBytes(feedPB, giftPB)

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(feedPB); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	var sm []byte
	sm = protowire.AppendTag(sm, 1, protowire.VarintType)
	sm = protowire.AppendVarint(sm, payloadTypeSCFeedPush)
	sm = protowire.AppendTag(sm, 2, protowire.VarintType)
	sm = protowire.AppendVarint(sm, compressionGzip)
	sm = protowire.AppendTag(sm, 3, protowire.BytesType)
	sm = protowire.AppendBytes(sm, gzBuf.Bytes())

	pt, comp, payload, err := decodeSocketMessage(sm)
	if err != nil {
		t.Fatalf("decodeSocketMessage error: %v", err)
	}
	if pt != payloadTypeSCFeedPush || comp != compressionGzip {
		t.Fatalf("unexpected header: pt=%d comp=%d", pt, comp)
	}
	gr, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	var out bytes.Buffer
	if _, err := out.ReadFrom(gr); err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	_ = gr.Close()

	comments, gifts, err := decodeFeedPush(out.Bytes())
	if err != nil {
		t.Fatalf("decodeFeedPush error: %v", err)
	}
	if len(comments) != 1 || comments[0].User != "老铁测试" || comments[0].Content != "小连牛逼！" {
		t.Fatalf("unexpected comments: %+v", comments)
	}
	if len(gifts) != 1 || gifts[0].User != "老铁测试" || gifts[0].GiftID != 1024 || gifts[0].Combo != 3 {
		t.Fatalf("unexpected gifts: %+v", gifts)
	}
}
