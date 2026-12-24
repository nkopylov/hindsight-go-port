"""Runs Hindsight with the ffmpeg program instead of PyAV, for a machine without PyAV: compare.py's --python
can be "PYTHON ffmpeg_media.py". Only the two steps that touch the file are replaced, so what is compared is how
Hindsight cuts windows, limits, stores and embeds; not PyAV's own reading of files, its error texts, nor its count of
decoded frames.
"""

import json
import subprocess
import tempfile
from pathlib import Path

from hindsight_api.knowledge import media


class FFmpegError(Exception):
    pass


class AV:
    FFmpegError = FFmpegError


def on_disk(data):
    if not isinstance(data, bytes):
        return str(data)
    with tempfile.NamedTemporaryFile(delete=False) as f:
        f.write(data)
    return f.name


def probe(data):
    show = "format=duration:stream=codec_type,width,height,avg_frame_rate"
    out = subprocess.run(["ffprobe", "-v", "error", "-show_entries", show, "-of", "json", on_disk(data)], capture_output=True)
    if out.returncode:
        raise media.MediaError("unreadable media: " + out.stderr.decode().strip().rsplit(": ", 1)[-1])
    header = json.loads(out.stdout)
    video = [s for s in header["streams"] if s["codec_type"] == "video"]
    num, den = map(int, (video[0]["avg_frame_rate"] if video else "0/1").split("/"))
    return media.MediaInfo(
        float(header["format"].get("duration", 0)), bool(video), any(s["codec_type"] == "audio" for s in header["streams"]),
        video[0]["width"] if video else 0, video[0]["height"] if video else 0, num / den if den else 0.0,
    )  # fmt: skip


def cut(data, w, *, video, audio, meter=None):
    with tempfile.TemporaryDirectory() as dir:
        out = Path(dir) / "clip.mp4"
        streams = (["-map", "0:v:0"] if video else []) + (["-map", "0:a:0"] if audio else [])
        done = subprocess.run(["ffmpeg", "-v", "error", "-ss", str(w.start), "-i", on_disk(data), "-t", str(w.end - w.start), *streams, "-ac", "1", str(out)])  # fmt: skip
        return None if done.returncode else out.read_bytes()


media._av, media.probe, media._cut = lambda: AV, probe, cut
if __name__ == "__main__":
    from hindsight_api.main import main

    main()
