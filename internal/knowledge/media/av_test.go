package media

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

func ffmpeg(t *testing.T, name string, args ...string) string {
	t.Helper()
	if !HasFFmpeg() {
		t.Skip("ffmpeg is not installed")
	}
	path := filepath.Join(t.TempDir(), name)
	out, err := exec.Command("ffmpeg", append(append([]string{"-nostdin", "-v", "error"}, args...), path)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

func lavfi(source string) []string { return []string{"-f", "lavfi", "-i", source} }

// tone is a sound, tone and picture together a video of 160x120 at 5 frames a second.
func tone(t *testing.T, name, seconds string, video bool) string {
	t.Helper()
	var args []string
	if video {
		args = lavfi("testsrc2=s=160x120:r=5:d=" + seconds)
	}
	return ffmpeg(t, name, append(args, lavfi("sine=r=16000:d="+seconds)...)...)
}

func splitAll(ctx context.Context, path string, kind Kind, o AVOptions) ([]kb.Draft, error) {
	var out []kb.Draft
	for d, err := range SplitAV(ctx, path, kind, o) {
		if err != nil {
			return out, err
		}
		out = append(out, d)
	}
	return out, nil
}

func starts(drafts []kb.Draft) []int {
	var out []int
	for _, d := range drafts {
		out = append(out, *d.StartMS)
	}
	return out
}

// probeClip is what a player finds in a window.
func probeClip(t *testing.T, d kb.Draft) avInfo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, d.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := probeAV(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

var usual = AVOptions{WindowSeconds: 30, OverlapSeconds: 5, MaxSeconds: 3600, MaxVideoWorkSeconds: 7200}

// testdata/av.json is written by testdata/av.py with Hindsight's media.py.
func TestWindowsAndWorkAreThoseOfHindsight(t *testing.T) {
	data, err := os.ReadFile("testdata/av.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Windows []struct {
			Args [3]float64
			Want [][2]float64
		}
		Work []struct {
			Duration, FPS, Limit float64
			Width, Height        int
			Seekable             bool
			Want                 string
		}
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases.Windows {
		got := [][2]float64{}
		for _, w := range avWindows(c.Args[0], c.Args[1], c.Args[2]) {
			got = append(got, [2]float64{w.start, w.end})
		}
		if !reflect.DeepEqual(got, c.Want) {
			t.Errorf("windows%v = %v, want %v", c.Args, got, c.Want)
		}
	}
	refusals := 0
	for _, c := range cases.Work {
		info := avInfo{duration: c.Duration, width: c.Width, height: c.Height, fps: c.FPS}
		spans, got := avWindows(c.Duration, 30, 5), ""
		if videoWork(info, spans) > c.Limit {
			refusals++
			got = tooMuchWork(info, spans, c.Limit, c.Seekable).Error()
		}
		if got != c.Want {
			t.Errorf("%+v:\n got %s", c, got)
		}
	}
	if len(cases.Windows) == 0 || refusals == 0 {
		t.Error("no cases")
	}
}

func TestAudioAndVideoAreCutIntoTimedWindows(t *testing.T) {
	ctx := context.Background()
	drafts, err := splitAll(ctx, tone(t, "a.m4a", "70", false), KindAudio, usual)
	if err != nil || !reflect.DeepEqual(starts(drafts), []int{0, 25000, 50000}) {
		t.Fatalf("%v, %v", starts(drafts), err)
	}
	last := drafts[2]
	if last.Modality != kb.Audio || last.MIME != "audio/mp4" || Extension(last) != "m4a" || math.Abs(float64(*last.EndMS-70000)) > 200 {
		t.Errorf("last window %v %v %v", last.Modality, last.MIME, *last.EndMS)
	}
	if info := probeClip(t, last); math.Abs(info.duration-20) > 0.2 || info.video >= 0 || info.audio < 0 {
		t.Errorf("last clip %+v", info)
	}
	drafts, err = splitAll(ctx, tone(t, "v.mp4", "40", true), KindVideo, usual)
	if err != nil || !reflect.DeepEqual(starts(drafts), []int{0, 25000}) {
		t.Fatalf("%v, %v", starts(drafts), err)
	}
	if d := drafts[1]; d.Modality != kb.Video || d.MIME != "video/mp4" || Extension(d) != "mp4" || string(d.Data[4:8]) != "ftyp" {
		t.Errorf("window %v %v", d.Modality, d.MIME)
	}
	if info := probeClip(t, drafts[1]); math.Abs(info.duration-15) > 0.3 || info.audio < 0 || info.width != 160 || info.height != 120 || info.fps != 5 {
		t.Errorf("clip %+v", info)
	}
	// The overlap is at most half a window.
	drafts, err = splitAll(ctx, tone(t, "b.wav", "8", false), KindAudio, AVOptions{WindowSeconds: 4, OverlapSeconds: 3, MaxSeconds: 60})
	if err != nil || !reflect.DeepEqual(starts(drafts), []int{0, 2000, 4000}) {
		t.Errorf("%v, %v", starts(drafts), err)
	}
}

func TestVideosOfOtherShapes(t *testing.T) {
	cover := ffmpeg(t, "cover.png", append(lavfi("color=red:s=64x64:d=1"), "-frames:v", "1")...)
	sound := tone(t, "s.wav", "4", false)
	noIndex := ffmpeg(t, "i.avi", append(lavfi("testsrc2=s=160x120:r=5:d=40"), "-c:v", "mpeg4")...)
	data, err := os.ReadFile(noIndex)
	if err != nil {
		t.Fatal(err)
	}
	if at := strings.LastIndex(string(data), "idx1"); at < 0 || os.WriteFile(noIndex, data[:at], 0o600) != nil {
		t.Fatal("no index to cut off")
	}
	for _, c := range []struct {
		name, path string
		kind       kb.Modality
		starts     []int
		w, h       int
	}{
		{"odd height", ffmpeg(t, "o.mp4", append(lavfi("color=red:s=160x121:r=5:d=8,format=rgb24"), "-c:v", "mpeg4", "-pix_fmt", "yuv420p")...), kb.Video, []int{0}, 158, 120},
		{"large", ffmpeg(t, "l.webm", append(lavfi("testsrc2=s=1280x720:r=5:d=2"), "-c:v", "mpeg4", "-f", "matroska")...), kb.Video, []int{0}, 854, 480},
		{"sound with a cover", ffmpeg(t, "c.mp4", "-i", sound, "-i", cover, "-map", "0", "-map", "1", "-c:v", "png", "-disposition:v", "attached_pic"), kb.Audio, []int{0}, 0, 0},
		{"sound ends first", ffmpeg(t, "e.mp4", append(lavfi("testsrc2=s=160x120:r=5:d=40"), lavfi("sine=d=5")...)...), kb.Video, []int{0, 25000}, 160, 120},
		{"no index", noIndex, kb.Video, []int{0, 25000}, 160, 120},
	} {
		t.Run(c.name, func(t *testing.T) {
			drafts, err := splitAll(context.Background(), c.path, KindVideo, usual)
			if err != nil || !reflect.DeepEqual(starts(drafts), c.starts) {
				t.Fatalf("%v, %v", starts(drafts), err)
			}
			d := drafts[len(drafts)-1]
			if info := probeClip(t, d); d.Modality != c.kind || info.width != c.w || info.height != c.h {
				t.Errorf("%s %+v", d.Modality, info)
			}
		})
	}
}

func TestRefusedMedia(t *testing.T) {
	ctx := context.Background()
	video, silent := tone(t, "v.mp4", "8", true), ffmpeg(t, "s.mp4", lavfi("testsrc2=s=160x120:r=5:d=2")...)
	file := func(name, content string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	limited := func(o AVOptions, work float64) AVOptions { o.MaxVideoWorkSeconds = work; return o }
	for _, c := range []struct {
		name, path string
		kind       Kind
		o          AVOptions
		want       string
	}{
		{"too long", video, KindAudio, AVOptions{WindowSeconds: 30, MaxSeconds: 5}, "media is 8s long; the limit is 5s"},
		{"no sound", silent, KindAudio, usual, "the file has no audio track"},
		{"no media", file("x.mp4", "not a video"), KindVideo, usual, "unreadable media: "},
		{"empty", file("x.mp3", ""), KindAudio, usual, "unreadable media: "},
		{"too much work", video, KindVideo, limited(usual, 1), "video is 160x120 at 5 fps for 8 s: cutting it is the work of 1 s"},
	} {
		_, err := splitAll(ctx, c.path, c.kind, c.o)
		if refused(t, err, c.want); strings.Contains(err.Error(), filepath.Dir(c.path)) {
			t.Errorf("%s names the file: %v", c.name, err)
		}
	}
	if drafts, err := splitAll(ctx, video, KindVideo, limited(usual, 2)); err != nil || len(drafts) != 1 {
		t.Errorf("within the limit: %d, %v", len(drafts), err)
	}
	info, err := probeAV(ctx, video)
	if err != nil {
		t.Fatal(err)
	}
	info.fps = 0.5
	for _, err = range cutAV(ctx, video, KindVideo, info, limited(usual, 0.5)) {
	}
	refused(t, err, "more work to cut than its header showed")

	// The header stays, the pictures and the sound do not.
	data, err := os.ReadFile(video)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(string(data), "mdat") + 4
	end := strings.Index(string(data), "moov") - 4
	for i := at; i < end; i++ {
		data[i] = 0xff
	}
	_, err = splitAll(ctx, file("d.mp4", string(data)), KindVideo, usual)
	refused(t, err, "no decodable video in the file")
}

func TestAPlaylistOpensNothingElse(t *testing.T) {
	video := tone(t, "secret.mp4", "4", true)
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer srv.Close()
	for name, content := range map[string]string{
		"concat.mp4": "ffconcat version 1.0\nfile secret.mp4\n",
		"list.m3u8":  "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:4,\nsecret.mp4\n#EXT-X-ENDLIST\n",
		"net.m3u8":   "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:4,\n" + srv.URL + "/a.ts\n#EXT-X-ENDLIST\n",
		"a.sdp":      "v=0\no=- 0 0 IN IP4 127.0.0.1\ns=x\nc=IN IP4 127.0.0.1\nt=0 0\nm=video 5004 RTP/AVP 96\na=rtpmap:96 H264/90000\n",
		"dash.mp4": `<?xml version="1.0"?><MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT4S"><Period><AdaptationSet><Representation id="1" bandwidth="1"><BaseURL>` +
			srv.URL + `/a.mp4</BaseURL></Representation></AdaptationSet></Period></MPD>`,
	} {
		path := filepath.Join(filepath.Dir(video), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := splitAll(context.Background(), path, KindVideo, usual)
		refused(t, err, "unreadable media: ")
	}
	if asked {
		t.Error("a file made ffprobe open an address")
	}
}

func TestWithoutFFmpegTheErrorSaysWhatToInstall(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := splitAll(context.Background(), "x.mp3", KindAudio, usual)
	refused(t, err, "install ffmpeg")
}

// fakePrograms puts shell scripts named ffmpeg and ffprobe on the PATH.
func fakePrograms(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
}

func TestAProgramThatHangsIsKilled(t *testing.T) {
	fakePrograms(t, "exec sleep 60\n")
	old := avProbeTime
	defer func() { avProbeTime = old }()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	begun := clock.MonoNow()
	if _, err := splitAll(ctx, "x.mp3", KindAudio, usual); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	avProbeTime = 200 * time.Millisecond
	_, err := splitAll(context.Background(), "x.mp3", KindAudio, usual)
	refused(t, err, "reading the media took longer than")
	if clock.Since(begun) > 20*time.Second {
		t.Error("the program was waited for")
	}
	if len(avSlots) != 0 {
		t.Error("a slot is still taken")
	}
}

func TestTheProgramsDoNotSeeTheServersKeys(t *testing.T) {
	t.Setenv("HINDSIGHT_API_LLM_API_KEY", "a-key")
	fakePrograms(t, `echo "[error] $(env)" >&2; exit 1`+"\n")
	out, log, err := runAV(context.Background(), time.Minute, "ffprobe", nil)
	if err == nil || !strings.Contains(log, "PATH=") || strings.Contains(log+string(out), "a-key") {
		t.Errorf("%v: %s", err, log)
	}
}
