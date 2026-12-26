package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultLastStartStorePath = "/srv/bililive/.appdata/last_start_times.json"

var (
	lastStartMu     sync.Mutex
	lastStartLoaded bool
	lastStartMap    = map[string]int64{}
)

func lastStartStorePath() string {
	if p := os.Getenv("LAST_START_STORE_PATH"); p != "" {
		return p
	}
	return defaultLastStartStorePath
}

func ensureLastStartLoadedLocked() {
	if lastStartLoaded {
		return
	}
	lastStartLoaded = true
	data, err := os.ReadFile(lastStartStorePath())
	if err != nil {
		return
	}
	var m map[string]int64
	if err := json.Unmarshal(data, &m); err == nil && m != nil {
		lastStartMap = m
	}
}

func getPersistedLastStartTime(liveID string) time.Time {
	if liveID == "" {
		return time.Time{}
	}
	lastStartMu.Lock()
	defer lastStartMu.Unlock()
	ensureLastStartLoadedLocked()
	ts, ok := lastStartMap[liveID]
	if !ok || ts <= 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0)
}

func savePersistedLastStartTime(liveID string, t time.Time) {
	if liveID == "" || t.IsZero() {
		return
	}
	ts := t.Unix()
	if ts <= 0 {
		return
	}
	lastStartMu.Lock()
	defer lastStartMu.Unlock()
	ensureLastStartLoadedLocked()
	if prev, ok := lastStartMap[liveID]; ok && prev == ts {
		return
	}
	lastStartMap[liveID] = ts

	path := lastStartStorePath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	buf, err := json.MarshalIndent(lastStartMap, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
}
