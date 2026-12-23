package douyin

import (
	"encoding/binary"
	"encoding/json"
	"testing"
)

func pbVarint(num uint64, v uint64) []byte {
	var buf [20]byte
	n := binary.PutUvarint(buf[:], (num<<3)|0)
	n += binary.PutUvarint(buf[n:], v)
	return buf[:n]
}

func pbBytes(num uint64, data []byte) []byte {
	var buf [20]byte
	n := binary.PutUvarint(buf[:], (num<<3)|2)
	n += binary.PutUvarint(buf[n:], uint64(len(data)))
	out := make([]byte, 0, n+len(data))
	out = append(out, buf[:n]...)
	out = append(out, data...)
	return out
}

func pbStr(num uint64, s string) []byte { return pbBytes(num, []byte(s)) }

func TestParseRoomLinkMicSync(t *testing.T) {
	hostUser := append([]byte{}, pbVarint(1, 3671962160205132)...)
	hostUser = append(hostUser, pbStr(3, "ChinaRain刘晓健")...)
	hostUser = append(hostUser, pbVarint(4, 1)...)
	hostUser = append(hostUser, pbStr(5, "War3最强媒体人")...)
	hostUser = append(hostUser, pbBytes(9, pbStr(1, "https://p3.douyinpic.com/100.jpeg"))...)
	hostUser = append(hostUser, pbBytes(10, pbStr(1, "https://p11.douyinpic.com/720.jpeg"))...)
	hostUser = append(hostUser, pbBytes(11, pbStr(1, "https://p11.douyinpic.com/1080.jpeg"))...)
	follow := append(pbVarint(1, 159), pbVarint(2, 157897)...)
	hostUser = append(hostUser, pbBytes(22, follow)...)
	hostUser = append(hostUser, pbStr(46, "MS4wLjABAAAAhost")...)
	hostUser = append(hostUser, pbStr(67, "231797728957")...)
	hostUser = append(hostUser, pbStr(1028, "3671962160205132")...)

	hostDev := pbBytes(3, pbStr(5, "windows"))
	hostEntry := append([]byte{}, pbBytes(1, hostUser)...)
	hostEntry = append(hostEntry, pbStr(3, "1_hostuid")...)
	hostEntry = append(hostEntry, pbVarint(5, 1)...)
	hostEntry = append(hostEntry, pbVarint(8, 1798031021)...)
	hostEntry = append(hostEntry, pbVarint(10, 1)...)
	hostEntry = append(hostEntry, pbBytes(11, hostDev)...)
	hostEntry = append(hostEntry, pbStr(17, "linkmic_host")...)

	guestUser := append([]byte{}, pbVarint(1, 61565587998)...)
	guestUser = append(guestUser, pbStr(3, "艾佛🐶")...)
	guestUser = append(guestUser, pbStr(46, "MS4wLjABAAAAguest")...)
	guestUser = append(guestUser, pbStr(1028, "61565587998")...)

	guestDev := pbBytes(3, pbStr(5, "iphone"))
	guestEntry := append([]byte{}, pbBytes(1, guestUser)...)
	guestEntry = append(guestEntry, pbStr(3, "19_guestuid")...)
	guestEntry = append(guestEntry, pbVarint(5, 2)...)
	guestEntry = append(guestEntry, pbVarint(8, 1798031022)...)
	guestEntry = append(guestEntry, pbVarint(10, 2)...)
	guestEntry = append(guestEntry, pbBytes(11, guestDev)...)
	guestEntry = append(guestEntry, pbStr(17, "linkmic_guest")...)

	body := append([]byte{}, pbBytes(1, hostEntry)...)
	body = append(body, pbBytes(1, guestEntry)...)
	body = append(body, pbBytes(3, pbStr(7, "new_audience"))...)
	body = append(body, pbVarint(8, 1798031022416)...)

	msg := append([]byte{}, pbVarint(2, 7722455845896096539)...)
	msg = append(msg, pbStr(3, "RoomLinkMicSyncData")...)
	msg = append(msg, pbVarint(4, 1798031022419)...)
	msg = append(msg, pbBytes(5, body)...)

	snap := ParseRoomLinkMicSync(msg)
	if snap == nil {
		t.Fatal("expected non-nil snapshot")
	}
	if snap.RoomID != 7722455845896096539 || snap.Scene != "new_audience" || len(snap.Participants) != 2 {
		t.Fatalf("unexpected snap: %+v", snap)
	}
	h, g := snap.Participants[0], snap.Participants[1]
	if h.Role != "host" || h.Nickname != "ChinaRain刘晓健" || h.DisplayID != "231797728957" || h.DevicePlatform != "windows" || h.FollowerCount != 157897 || h.AvatarLarge != "https://p11.douyinpic.com/1080.jpeg" || h.ProfileURL != "https://www.douyin.com/user/MS4wLjABAAAAhost" {
		t.Fatalf("unexpected host: %+v", h)
	}
	if g.Role != "guest" || g.Nickname != "艾佛🐶" || g.DevicePlatform != "iphone" || g.LinkMicIDStr != "19_guestuid" || g.ProfileURL != "https://www.douyin.com/user/MS4wLjABAAAAguest" {
		t.Fatalf("unexpected guest: %+v", g)
	}
}

func TestParseBackupSEIGrids(t *testing.T) {
	ad, _ := json.Marshal(map[string]any{
		"timestamp": 1798030367503,
		"ui_layout": 13,
		"grids": []map[string]any{
			{"p": -1, "type": 1, "talk": 1, "uid_str": "1_hostuid"},
			{"p": 0, "type": 2, "talk": 0, "uid_str": "19_guestuid"},
		},
	})
	sei, _ := json.Marshal(map[string]any{"app_data": string(ad)})
	arr, _ := json.Marshal([]map[string]any{{"sei": string(sei)}})
	payload := pbBytes(4, arr)

	snap := ParseBackupSEIGrids(payload)
	if snap == nil || len(snap.Grids) != 2 || snap.UILayout != 13 {
		t.Fatalf("unexpected sei snap: %+v", snap)
	}
	if snap.Grids[0].Talk != 1 || snap.Grids[0].UidStr != "1_hostuid" {
		t.Fatalf("unexpected grid[0]: %+v", snap.Grids[0])
	}
}
