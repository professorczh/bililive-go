package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultSessionHistoryPath = "/srv/bililive/.appdata/session_history.json"
	maxSessionsPerRoom        = 20
)

type SessionRecord struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

var (
	sessionMu     sync.Mutex
	sessionLoaded bool
	sessionMap    = map[string][]SessionRecord{}
)

func sessionHistoryPath() string {
	if p := os.Getenv("SESSION_HISTORY_PATH"); p != "" {
		return p
	}
	return defaultSessionHistoryPath
}

func ensureSessionsLoadedLocked() {
	if sessionLoaded {
		return
	}
	sessionLoaded = true
	data, err := os.ReadFile(sessionHistoryPath())
	if err != nil {
		return
	}
	var m map[string][]SessionRecord
	if err := json.Unmarshal(data, &m); err == nil && m != nil {
		sessionMap = m
	}
}

func saveSessionsLocked() {
	path := sessionHistoryPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	buf, err := json.MarshalIndent(sessionMap, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
}

func RecordSessionStart(liveID string, t time.Time) time.Time {
	if liveID == "" || t.IsZero() {
		return t
	}
	ts := t.Unix()
	if ts <= 0 {
		return t
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	ensureSessionsLoadedLocked()

	list := sessionMap[liveID]
	// If the latest session is still open (end == 0):
	// - If it started within the last 12h, treat this as a container restart / reconnect of the SAME broadcast (keep original start!)
	// - Otherwise mark the stale open session as unknown-end (-1) so two rows can never both be "live"
	if len(list) > 0 && list[0].End == 0 {
		if list[0].Start > 0 && ts-list[0].Start < 12*3600 {
			return time.Unix(list[0].Start, 0)
		}
		list[0].End = -1
	}
	rec := SessionRecord{Start: ts, End: 0}
	list = append([]SessionRecord{rec}, list...)
	if len(list) > maxSessionsPerRoom {
		list = list[:maxSessionsPerRoom]
	}
	sessionMap[liveID] = list
	saveSessionsLocked()
	return t
}

func RecordSessionEnd(liveID string, t time.Time) {
	if liveID == "" || t.IsZero() {
		return
	}
	ts := t.Unix()
	if ts <= 0 {
		return
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	ensureSessionsLoadedLocked()

	list := sessionMap[liveID]
	if len(list) == 0 {
		sessionMap[liveID] = []SessionRecord{{Start: 0, End: ts}}
	} else if list[0].End == 0 {
		list[0].End = ts
		sessionMap[liveID] = list
	} else if ts > list[0].End {
		list[0].End = ts
		sessionMap[liveID] = list
	}
	saveSessionsLocked()
}

func GetRecentSessions(liveID string, limit int) []SessionRecord {
	if liveID == "" || limit <= 0 {
		return nil
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	ensureSessionsLoadedLocked()
	list := sessionMap[liveID]
	if len(list) == 0 {
		return nil
	}
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]SessionRecord, len(list))
	copy(out, list)
	return out
}
