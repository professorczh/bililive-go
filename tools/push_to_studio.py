import os, subprocess, time, urllib.parse

VIDEO_ROOT = '/mnt/mmcblk2p4/bililive-go/videos'
UPLOAD_BASE = 'http://192.168.1.6:18085/api/upload/'
EXTS = ('.flv', '.mp4', '.m4a', '.aac', '.mp3', '.wav', '.ts', '.paid')
LOCK_FILE = '/tmp/push_to_studio.lock'

if os.path.exists(LOCK_FILE) and (time.time() - os.path.getmtime(LOCK_FILE) < 600):
    raise SystemExit(0)
open(LOCK_FILE, 'w').close()

def upload_file(path):
    url = UPLOAD_BASE + urllib.parse.quote(os.path.basename(path))
    res = subprocess.run(['curl', '-g', '-sS', '-f', '-T', path, url], capture_output=True, text=True)
    return res.returncode == 0 and '"ok": true' in res.stdout, res.stderr

try:
    now = time.time()
    for root, _, files in os.walk(VIDEO_ROOT):
        for fn in sorted(files):
            if not fn.lower().endswith(EXTS):
                continue
            fp = os.path.join(root, fn)
            if now - os.path.getmtime(fp) < 30:
                continue
            if subprocess.run(['fuser', fp], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
                continue
            stem = os.path.splitext(fp)[0]
            sidecars = [p for p in (stem + '.ass', stem + '_heat.json', stem + '_guests.json') if os.path.exists(p)]
            for sc in sidecars:
                ok_sc, err_sc = upload_file(sc)
                if ok_sc:
                    print('Uploaded sidecar:', os.path.basename(sc))
                else:
                    print('Sidecar failed:', os.path.basename(sc), err_sc)
            ok, err = upload_file(fp)
            if ok:
                os.remove(fp)
                for sc in sidecars:
                    if os.path.exists(sc):
                        os.remove(sc)
                print('Uploaded & removed:', fn)
            else:
                print('Failed:', fn, err)
finally:
    if os.path.exists(LOCK_FILE):
        os.remove(LOCK_FILE)
