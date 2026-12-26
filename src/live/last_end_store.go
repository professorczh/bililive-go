package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultLastEndStorePath = "/srv/bililive/.appdata/last_end_times.json"

var (
	lastEndMu     sync.Mutex
	lastEndLoaded bool
	lastEndMap    = map[string]int64{}
)

func lastEndStorePath() string {
	if p := os.Getenv("LAST_END_STORE_PATH"); p != "" {
		return p
	}
	return defaultLastEndStorePath
}

func ensureLastEndLoadedLocked() {
	if lastEndLoaded {
		return
	}
	lastEndLoaded = true
	data, err := os.ReadFile(lastEndStorePath())
	if err != nil {
		return
	}
	var m map[string]int64
	if err := json.Unmarshal(data, &m); err == nil && m != nil {
		lastEndMap = m
	}
}

func GetLastEndTime(liveID string) time.Time {
	if liveID == "" {
		return time.Time{}
	}
	lastEndMu.Lock()
	defer lastEndMu.Unlock()
	ensureLastEndLoadedLocked()
	ts, ok := lastEndMap[liveID]
	if !ok || ts <= 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0)
}

func SaveLastEndTime(liveID string, t time.Time) {
	if liveID == "" || t.IsZero() {
		return
	}
	ts := t.Unix()
	if ts <= 0 {
		return
	}
	lastEndMu.Lock()
	defer lastEndMu.Unlock()
	ensureLastEndLoadedLocked()
	if prev, ok := lastEndMap[liveID]; ok && prev == ts {
		return
	}
	lastEndMap[liveID] = ts

	path := lastEndStorePath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	buf, err := json.MarshalIndent(lastEndMap, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
}
