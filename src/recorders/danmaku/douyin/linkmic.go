package douyin

import (
	"encoding/binary"
	"encoding/json"
	"strings"
)

// LinkMicParticipant captures full metadata of a host or guest from RoomLinkMicSyncData.
type LinkMicParticipant struct {
	Role           string `json:"role"` // "host" or "guest"
	UserID         uint64 `json:"user_id"`
	IDStr          string `json:"id_str,omitempty"`
	SecUID         string `json:"sec_uid,omitempty"`
	DisplayID      string `json:"display_id,omitempty"`
	ProfileURL     string `json:"profile_url,omitempty"`
	Nickname       string `json:"nickname"`
	Gender         uint64 `json:"gender,omitempty"` // 0 unknown, 1 male, 2 female
	Signature      string `json:"signature,omitempty"`
	AvatarThumb    string `json:"avatar_100,omitempty"`
	AvatarMedium   string `json:"avatar_720,omitempty"`
	AvatarLarge    string `json:"avatar_1080,omitempty"`
	FollowingCount uint64 `json:"following_count,omitempty"`
	FollowerCount  uint64 `json:"follower_count,omitempty"`
	LinkMicIDStr   string `json:"uid_str,omitempty"`
	LinkMicUniqID  string `json:"linkmic_unique_id,omitempty"`
	DevicePlatform string `json:"device_platform,omitempty"`
	JoinTimeSec    uint64 `json:"join_time_sec,omitempty"`
}

// LinkMicSyncSnapshot is a decoded WebcastRoomDataSyncMessage("RoomLinkMicSyncData").
type LinkMicSyncSnapshot struct {
	RoomID       uint64               `json:"room_id"`
	SyncTimeMs   uint64               `json:"sync_time_ms"`
	Scene        string               `json:"scene,omitempty"`
	Participants []LinkMicParticipant `json:"participants"`
}

// SEIGridState represents one mic slot from WebcastBackupSEIMessage.
type SEIGridState struct {
	P      int    `json:"p"` // -1 usually host, 0..N guests
	Type   int    `json:"type"`
	Talk   int    `json:"talk"` // 0 silent, 1 speaking
	UidStr string `json:"uid_str"`
}

// SEIGridSnapshot is a decoded WebcastBackupSEIMessage app_data frame.
type SEIGridSnapshot struct {
	TimestampMs int64          `json:"timestamp_ms"`
	UILayout    int            `json:"ui_layout"`
	Grids       []SEIGridState `json:"grids"`
}

type protoField struct {
	num    uint64
	wire   uint64
	varint uint64
	bytes  []byte
}

func scanProto(b []byte) []protoField {
	var fields []protoField
	i := 0
	for i < len(b) {
		key, n := binary.Uvarint(b[i:])
		if n <= 0 {
			break
		}
		i += n
		num := key >> 3
		wire := key & 7
		if num == 0 {
			break
		}
		switch wire {
		case 0:
			v, vn := binary.Uvarint(b[i:])
			if vn <= 0 {
				return fields
			}
			i += vn
			fields = append(fields, protoField{num: num, wire: wire, varint: v})
		case 2:
			l, ln := binary.Uvarint(b[i:])
			if ln <= 0 || i+ln+int(l) > len(b) {
				return fields
			}
			i += ln
			sub := b[i : i+int(l)]
			i += int(l)
			fields = append(fields, protoField{num: num, wire: wire, bytes: sub})
		case 1:
			if i+8 > len(b) {
				return fields
			}
			i += 8
		case 5:
			if i+4 > len(b) {
				return fields
			}
			i += 4
		default:
			return fields
		}
	}
	return fields
}

func parseAvatarURL(imgBytes []byte) string {
	for _, f := range scanProto(imgBytes) {
		if f.num == 1 && f.wire == 2 && len(f.bytes) > 0 {
			return string(f.bytes)
		}
	}
	return ""
}

// ParseRoomLinkMicSync parses a WebcastRoomDataSyncMessage payload and returns
// a snapshot if its sync key (field 3) is "RoomLinkMicSyncData".
func ParseRoomLinkMicSync(payload []byte) *LinkMicSyncSnapshot {
	var roomID uint64
	var syncKey string
	var syncTimeMs uint64
	var body []byte

	for _, f := range scanProto(payload) {
		switch f.num {
		case 2:
			if f.wire == 0 {
				roomID = f.varint
			}
		case 3:
			if f.wire == 2 {
				syncKey = string(f.bytes)
			}
		case 4:
			if f.wire == 0 {
				syncTimeMs = f.varint
			}
		case 5:
			if f.wire == 2 {
				body = f.bytes
			}
		}
	}
	if syncKey != "RoomLinkMicSyncData" || len(body) == 0 {
		return nil
	}

	snap := &LinkMicSyncSnapshot{
		RoomID:     roomID,
		SyncTimeMs: syncTimeMs,
	}

	for _, bf := range scanProto(body) {
		switch bf.num {
		case 1: // repeated linked user entry
			if bf.wire != 2 {
				continue
			}
			p := parseParticipant(bf.bytes)
			if p.UserID != 0 || p.Nickname != "" || p.LinkMicIDStr != "" {
				snap.Participants = append(snap.Participants, p)
			}
		case 3: // scene info
			if bf.wire == 2 {
				for _, sf := range scanProto(bf.bytes) {
					if sf.num == 7 && sf.wire == 2 {
						snap.Scene = string(sf.bytes)
					}
				}
			}
		case 8:
			if bf.wire == 0 && bf.varint > 0 {
				snap.SyncTimeMs = bf.varint
			}
		}
	}

	if len(snap.Participants) == 0 {
		return nil
	}
	return snap
}

func parseParticipant(entry []byte) LinkMicParticipant {
	var p LinkMicParticipant
	var roleType uint64
	var linkType uint64

	for _, ef := range scanProto(entry) {
		switch ef.num {
		case 1: // User message
			if ef.wire != 2 {
				continue
			}
			for _, uf := range scanProto(ef.bytes) {
				switch uf.num {
				case 1:
					if uf.wire == 0 {
						p.UserID = uf.varint
					}
				case 3:
					if uf.wire == 2 {
						p.Nickname = string(uf.bytes)
					}
				case 4:
					if uf.wire == 0 {
						p.Gender = uf.varint
					}
				case 5:
					if uf.wire == 2 {
						p.Signature = string(uf.bytes)
					}
				case 9:
					if uf.wire == 2 {
						p.AvatarThumb = parseAvatarURL(uf.bytes)
					}
				case 10:
					if uf.wire == 2 {
						p.AvatarMedium = parseAvatarURL(uf.bytes)
					}
				case 11:
					if uf.wire == 2 {
						p.AvatarLarge = parseAvatarURL(uf.bytes)
					}
				case 22: // FollowInfo
					if uf.wire == 2 {
						for _, ff := range scanProto(uf.bytes) {
							if ff.num == 1 && ff.wire == 0 {
								p.FollowingCount = ff.varint
							} else if ff.num == 2 && ff.wire == 0 {
								p.FollowerCount = ff.varint
							}
						}
					}
				case 46:
					if uf.wire == 2 {
						p.SecUID = string(uf.bytes)
						if strings.HasPrefix(p.SecUID, "MS4wLjAB") {
							p.ProfileURL = "https://www.douyin.com/user/" + p.SecUID
						}
					}
				case 67:
					if uf.wire == 2 {
						p.DisplayID = string(uf.bytes)
					}
				case 1028:
					if uf.wire == 2 {
						p.IDStr = string(uf.bytes)
					}
				}
			}
		case 3:
			if ef.wire == 2 {
				p.LinkMicIDStr = string(ef.bytes)
			}
		case 5:
			if ef.wire == 0 {
				roleType = ef.varint
			}
		case 8:
			if ef.wire == 0 {
				p.JoinTimeSec = ef.varint
			}
		case 10:
			if ef.wire == 0 {
				linkType = ef.varint
			}
		case 11: // nested device/session info -> field 3 -> field 5 = platform
			if ef.wire == 2 {
				for _, mf := range scanProto(ef.bytes) {
					if mf.num == 3 && mf.wire == 2 {
						for _, df := range scanProto(mf.bytes) {
							if df.num == 5 && df.wire == 2 {
								p.DevicePlatform = string(df.bytes)
							}
						}
					}
				}
			}
		case 17:
			if ef.wire == 2 {
				p.LinkMicUniqID = string(ef.bytes)
			}
		}
	}

	if roleType == 1 || linkType == 1 || strings.HasPrefix(p.LinkMicIDStr, "1_") {
		p.Role = "host"
	} else {
		p.Role = "guest"
	}
	return p
}

// ParseBackupSEIGrids extracts mic grids and real-time talk flags from WebcastBackupSEIMessage.
func ParseBackupSEIGrids(payload []byte) *SEIGridSnapshot {
	var raw string
	for _, f := range scanProto(payload) {
		if f.num == 4 && f.wire == 2 {
			raw = string(f.bytes)
			break
		}
	}
	if raw == "" {
		return nil
	}
	var arr []struct {
		SEI string `json:"sei"`
	}
	if err := json.Unmarshal([]byte(raw), &arr); err != nil || len(arr) == 0 {
		return nil
	}
	var seiObj struct {
		AppData string `json:"app_data"`
	}
	if err := json.Unmarshal([]byte(arr[0].SEI), &seiObj); err != nil || seiObj.AppData == "" {
		return nil
	}
	var ad struct {
		Timestamp int64          `json:"timestamp"`
		UILayout  int            `json:"ui_layout"`
		Grids     []SEIGridState `json:"grids"`
	}
	if err := json.Unmarshal([]byte(seiObj.AppData), &ad); err != nil || len(ad.Grids) == 0 {
		return nil
	}
	return &SEIGridSnapshot{
		TimestampMs: ad.Timestamp,
		UILayout:    ad.UILayout,
		Grids:       ad.Grids,
	}
}
