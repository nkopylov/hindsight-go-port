"""Writes av.json: the windows, the work and the refusals of audio and video by Hindsight's own media.py.

    PYTHON av.py > av.json
"""

import json
import random

from hindsight_api.knowledge import media

r = random.Random(7)
windows, work = [], []
for _ in range(80):
    args = r.choice([0, 1, 5, 42, 59.99, 60, 61, 120, 130.5, 3600, r.uniform(0, 400), r.uniform(0, 8000)]), r.choice([4, 30, 60, 1800]), r.choice([0, 1, 2, 5, 15])  # fmt: skip
    windows.append({"args": args, "want": [[w.start, w.end] for w in media.windows(*args)]})
for _ in range(80):
    w, h = r.choice([(1920, 1080), (3840, 2160), (160, 120), (1280, 718), (0, 0), (7680, 4320)])
    info = media.MediaInfo(r.uniform(1, 20000), True, True, w, h, r.choice([0.0, 5.0, 23.976, 29.97, 30.0, 59.94, 240.0]), r.random() < 0.5)
    limit = r.choice([0.5, 1, 60, 600, 7200])
    try:
        media._check_video_work(info, media.windows(info.duration, 30, 5), limit)
        want = ""
    except media.MediaWorkError as exc:
        want = str(exc)
    work.append({"duration": info.duration, "width": w, "height": h, "fps": info.fps, "seekable": info.seekable, "limit": limit, "want": want})
print(json.dumps({"windows": windows, "work": work}, separators=(",", ":")))
