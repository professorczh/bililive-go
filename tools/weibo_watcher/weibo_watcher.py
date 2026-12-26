#!/usr/bin/env python3
"""
Weibo Live Auto-Discovery Watcher for bililive-go (runs on 192.168.1.254 via cron).
Polls monitored Weibo blogger UIDs every 2 minutes, detects new wblive/p/show/1022:... posts,
verifies via show_pc_live.json that data.status == 1 (LIVE now, NOT a replay),
and automatically registers the new live room in bililive-go via POST /api/lives.
"""

import gzip
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

BASE_DIR = "/mnt/mmcblk2p4/bililive-go"
CONFIG_YML = os.path.join(BASE_DIR, "config.yml")
WATCH_LIST_FILE = os.path.join(BASE_DIR, "weibo_watch_list.json")
SEEN_FILE = os.path.join(BASE_DIR, "weibo_seen.json")
BILILIVE_API = "http://127.0.0.1:8090/api/lives"

UA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
LIVE_ID_RE = re.compile(r"(?:1022|1042152):[0-9]{15,}")


def log(msg: str) -> None:
    ts = time.strftime("%Y-%m-%d %H:%M:%S")
    print(f"[{ts}] {msg}", flush=True)


def load_weibo_cookie() -> str:
    if not os.path.exists(CONFIG_YML):
        return ""
    txt = open(CONFIG_YML, "r", encoding="utf-8", errors="replace").read()
    m = re.search(r"^\s*weibo\.com:\s*(.+)$", txt, flags=re.MULTILINE)
    if not m:
        return ""
    return m.group(1).strip().strip('"').strip("'")


def http_get_json(url: str, headers: dict, timeout: int = 10) -> dict:
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=timeout) as r:
        raw = r.read()
        if raw[:2] == b"\x1f\x8b":
            raw = gzip.decompress(raw)
        return json.loads(raw.decode("utf-8", errors="replace"))


def load_json(path: str, default):
    if not os.path.exists(path):
        return default
    try:
        return json.load(open(path, "r", encoding="utf-8"))
    except Exception:
        return default


def save_json(path: str, data) -> None:
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
    os.replace(tmp, path)


def existing_live_urls() -> set:
    try:
        items = http_get_json(BILILIVE_API, {"User-Agent": UA}, timeout=6)
        return {it.get("live_url", "") for it in items if isinstance(it, dict)}
    except Exception as e:
        log(f"WARN: failed to query bililive-go /api/lives: {e}")
        return set()


def add_room_to_bililive(live_id: str, listen: bool = True) -> bool:
    live_url = f"https://weibo.com/l/wblive/p/show/{live_id}"
    payload = json.dumps([{"url": live_url, "listen": listen}]).encode("utf-8")
    req = urllib.request.Request(
        BILILIVE_API,
        data=payload,
        headers={"Content-Type": "application/json", "User-Agent": UA},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            body = r.read().decode("utf-8", errors="replace")
            log(f"ADDED {live_url} -> HTTP {r.status} {body[:160]}")
            return 200 <= r.status < 300
    except Exception as e:
        log(f"ERROR adding {live_url}: {e}")
        return False


def check_live_status(live_id: str, cookie: str) -> tuple:
    url = f"https://weibo.com/l/!/2/wblive/room/show_pc_live.json?live_id={live_id}"
    headers = {"User-Agent": UA, "Referer": f"https://weibo.com/l/wblive/p/show/{live_id}"}
    if cookie:
        headers["Cookie"] = cookie
    try:
        d = http_get_json(url, headers, timeout=10)
        if d.get("error_code") != 0:
            return (-1, "")
        data = d.get("data") or {}
        return (int(data.get("status", -1)), str(data.get("title", "")))
    except Exception as e:
        log(f"WARN: show_pc_live failed for {live_id}: {e}")
        return (-1, "")


def main() -> int:
    watch_list = load_json(WATCH_LIST_FILE, [])
    if not watch_list:
        log("No UIDs in weibo_watch_list.json, exiting.")
        return 0

    cookie = load_weibo_cookie()
    if not cookie or "SUB=" not in cookie or "SUBP=" not in cookie:
        log("ERROR: weibo.com cookie missing SUB or SUBP in config.yml — please update Cookie in 8090 WebUI.")
        return 1

    seen = set(load_json(SEEN_FILE, []))
    existing_urls = existing_live_urls()
    changed = False

    for entry in watch_list:
        uid = str(entry.get("uid", "")).strip()
        name = entry.get("name", uid)
        if not uid:
            continue

        api_url = f"https://weibo.com/ajax/statuses/mymblog?uid={uid}&page=1&feature=0"
        headers = {
            "User-Agent": UA,
            "Referer": f"https://weibo.com/u/{uid}",
            "X-Requested-With": "XMLHttpRequest",
            "Accept": "application/json, text/plain, */*",
            "Cookie": cookie,
        }
        try:
            res = http_get_json(api_url, headers, timeout=10)
        except Exception as e:
            log(f"ERROR: timeline fetch failed for {name} ({uid}): {e}")
            continue

        if res.get("ok") == -100:
            log(f"ERROR: Weibo Cookie EXPIRED (ok=-100 login redirect) for {name} ({uid}). Please refresh Cookie in 8090 WebUI.")
            return 2

        posts = (res.get("data") or {}).get("list") or []
        found_ids = set()
        for post in posts[:15]:
            raw_post = json.dumps(post, ensure_ascii=False)
            for lid in LIVE_ID_RE.findall(raw_post):
                found_ids.add(lid)

        for lid in sorted(found_ids):
            live_url = f"https://weibo.com/l/wblive/p/show/{lid}"
            if lid in seen:
                continue
            status, title = check_live_status(lid, cookie)
            if status == 1:
                if live_url not in existing_urls:
                    log(f"LIVE DETECTED for {name}: {lid} ({title})")
                    if add_room_to_bililive(lid, listen=True):
                        existing_urls.add(live_url)
                seen.add(lid)
                changed = True
            elif status == 3:
                # Already finished replay -> mark seen so we don't keep polling it
                seen.add(lid)
                changed = True

    if changed:
        save_json(SEEN_FILE, sorted(seen)[-200:])
    return 0


if __name__ == "__main__":
    sys.exit(main())
