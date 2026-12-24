package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

const (
	// avAtOnce bounds the ffmpeg processes of the server, each of avThreads threads.
	avAtOnce  = 2
	avThreads = "2"
	avLogTail = 64 << 10
	maxFPS    = 120

	// frameWorkMegapixels is the part of a frame's work that does not depend on its size, in megapixels decoded.
	frameWorkMegapixels = 9.5
	// workHeadroom is how far decoding may run past the estimate: a seek lands on the keyframe before a window.
	workHeadroom = 1.5

	workSetting = "HINDSIGHT_API_KB_MAX_VIDEO_WORK_SECONDS"
)

// avFormats are the containers ffmpeg may open: none that reads other files or addresses, as playlists do.
const avFormats = "aac,ac3,aiff,amr,ape,asf,au,av1,avi,caf,dts,dv,eac3,flac,flv,h264,hevc,ivf,m4v,matroska,mov,mp3,mp4,mpc,mpc8,mpeg," +
	"mpegts,mpegvideo,mxf,obu,ogg,rm,tta,voc,w64,wav,webm,wv"

var (
	avSlots     = make(chan struct{}, avAtOnce)
	avProbeTime = time.Minute
	// avCutTime is added to the media's length, as the longest one window may take.
	avCutTime = 2 * time.Minute

	// referenceSecondWork is the unit of the work limit: a second of 1080p video at 30 frames a second.
	referenceSecondWork = 30 * frameWork(1920, 1080)

	errNoFFmpeg = errorf("audio and video files need the programs ffmpeg and ffprobe, which this server does not find on its PATH: " +
		"install ffmpeg (apt-get install ffmpeg, apk add ffmpeg or brew install ffmpeg) and upload the file again")

	logPrefix     = regexp.MustCompile(`^(\[[^\]]*\] ?)+`)
	packetsMuxed  = regexp.MustCompile(`Output stream #.* (\d+) packets muxed`)
	framesDecoded = regexp.MustCompile(`Input stream #.*\(video\).* (\d+) frames decoded`)
)

// AVOptions are the settings an audio or video file is cut with.
type AVOptions struct {
	WindowSeconds  int
	OverlapSeconds int
	MaxSeconds     int
	// MaxVideoWorkSeconds bounds the work of cutting a video, in seconds of 1080p 30 fps video; 0 is no limit.
	MaxVideoWorkSeconds float64
}

type avWindow struct{ start, end float64 }

// avInfo is what the header of a file says. The streams are -1 when there is none.
type avInfo struct {
	duration      float64
	video, audio  int
	width, height int
	fps           float64
	// rate is the frame rate of the windows; audioKnown is false for sound ffmpeg cannot decode.
	rate       string
	audioKnown bool
}

// HasFFmpeg tells whether audio and video files can be cut here.
func HasFFmpeg() bool {
	_, _, err := avPrograms()
	return err == nil
}

func avPrograms() (ffmpeg, ffprobe string, err error) {
	if ffmpeg, err = exec.LookPath("ffmpeg"); err == nil {
		ffprobe, err = exec.LookPath("ffprobe")
	}
	if err != nil {
		return "", "", errNoFFmpeg
	}
	return ffmpeg, ffprobe, nil
}

// SplitAV cuts the file at path into m4a windows of sound or mp4 windows of video with sound, at most 480 pixels
// high. Windows are cut as they are asked for; one that holds nothing readable is left out.
func SplitAV(ctx context.Context, path string, kind Kind, o AVOptions) iter.Seq2[kb.Draft, error] {
	return func(yield func(kb.Draft, error) bool) {
		info, err := probeAV(ctx, path)
		if err != nil {
			yield(kb.Draft{}, err)
			return
		}
		cutAV(ctx, path, kind, info, o)(yield)
	}
}

func cutAV(ctx context.Context, path string, kind Kind, info avInfo, o AVOptions) iter.Seq2[kb.Draft, error] {
	return func(yield func(kb.Draft, error) bool) {
		fail := func(err error) { yield(kb.Draft{}, err) }
		if info.duration <= 0 {
			fail(errorf("could not read the media duration"))
			return
		}
		if info.duration > float64(o.MaxSeconds) {
			fail(errorf("media is %.0fs long; the limit is %ds", info.duration, o.MaxSeconds))
			return
		}
		if kind == KindVideo && info.video < 0 {
			kind = KindAudio
		}
		if kind == KindAudio && info.audio < 0 {
			fail(errorf("the file has no audio track"))
			return
		}
		spans := avWindows(info.duration, float64(o.WindowSeconds), float64(min(o.OverlapSeconds, o.WindowSeconds/2)))
		metered := kind == KindVideo && o.MaxVideoWorkSeconds > 0
		if metered && videoWork(info, spans) > o.MaxVideoWorkSeconds {
			fail(tooMuchWork(info, spans, o.MaxVideoWorkSeconds, seekable(ctx, path, info)))
			return
		}
		left := math.Inf(1)
		if metered {
			left = o.MaxVideoWorkSeconds * referenceSecondWork * workHeadroom
		}
		modality, mime := kb.Audio, "audio/mp4"
		if kind == KindVideo {
			modality, mime = kb.Video, "video/mp4"
		}
		cutAny, damage := false, ""
		for _, w := range spans {
			c, err := cutWindow(ctx, path, w, info, kind, left)
			if err != nil {
				fail(err)
				return
			}
			if left -= float64(c.decoded) * frameWork(info.width, info.height); left < 0 {
				fail(errorf("the video took more work to cut than its header showed (more frames than it declares, or a file that "+
					"does not seek), past the limit of %s of 1080p 30 fps video (%s)", spanText(o.MaxVideoWorkSeconds), workSetting))
				return
			}
			if c.data == nil {
				if c.damage != "" {
					damage = ": " + c.damage
				}
				continue
			}
			cutAny = true
			start, end := int(w.start*1000), int(w.end*1000)
			if !yield(kb.Draft{Modality: modality, Data: c.data, MIME: mime, StartMS: &start, EndMS: &end}, nil) {
				return
			}
		}
		if !cutAny {
			fail(errorf("no decodable %s in the file%s", kind, damage))
		}
	}
}

// avWindows cover duration; a tail shorter than a third of a window is folded into the last one.
func avWindows(duration, length, overlap float64) []avWindow {
	if duration <= 0 {
		return nil
	}
	if duration <= length {
		return []avWindow{{0, duration}}
	}
	step := max(length-overlap, 1)
	var out []avWindow
	for i := range int(math.Ceil((duration - overlap) / step)) {
		if start := float64(i) * step; start < duration {
			out = append(out, avWindow{start, min(start+length, duration)})
		}
	}
	if n := len(out); n > 1 && out[n-1].end-out[n-1].start < length/3 {
		out[n-2].end = out[n-1].end
		out = out[:n-1]
	}
	return out
}

func frameWork(width, height int) float64 {
	return 1 + float64(width*height)/1e6/frameWorkMegapixels
}

// videoWork is the work of cutting spans, in seconds of 1080p 30 fps video: measured, a frame costs a fixed part
// for encoding and a part by its pixels for decoding.
func videoWork(info avInfo, spans []avWindow) float64 {
	seconds := 0.0
	for _, w := range spans {
		seconds += w.end - w.start
	}
	return seconds * info.framesPerSecond() * frameWork(info.width, info.height) / referenceSecondWork
}

func (i avInfo) framesPerSecond() float64 {
	if i.fps > 0 {
		return i.fps
	}
	return 30
}

func spanText(seconds float64) string {
	switch {
	case seconds < 90:
		return fmt.Sprintf("%.0f s", seconds)
	case seconds < 5400:
		return fmt.Sprintf("%.0f min", seconds/60)
	}
	return fmt.Sprintf("%.1f h", seconds/3600)
}

func tooMuchWork(info avInfo, spans []avWindow, limit float64, seekable bool) error {
	work := videoWork(info, spans)
	hint := "the file has no seek index, so every window is decoded from its start; saving it again as MP4 adds one"
	if seekable {
		hint = fmt.Sprintf("at this size and frame rate about %s fits; a lower resolution or frame rate fits more", spanText(info.duration*limit/work))
	}
	return errorf("video is %dx%d at %.0f fps for %s: cutting it is the work of %s of 1080p 30 fps video, and the limit is %s (%s); %s",
		info.width, info.height, info.framesPerSecond(), spanText(info.duration), spanText(work), spanText(limit), workSetting, hint)
}

func probeAV(ctx context.Context, path string) (avInfo, error) {
	out, err := ffprobe(ctx, path, "-show_entries",
		"format=duration:stream=index,codec_type,codec_name,width,height,avg_frame_rate,r_frame_rate,duration:stream_disposition=attached_pic",
		"-of", "json")
	if err != nil {
		return avInfo{}, err
	}
	var header struct {
		Format  struct{ Duration string }
		Streams []struct {
			Index         int
			CodecType     string `json:"codec_type"`
			CodecName     string `json:"codec_name"`
			Width, Height int
			AvgFrameRate  string `json:"avg_frame_rate"`
			RFrameRate    string `json:"r_frame_rate"`
			Duration      string
			Disposition   struct {
				AttachedPic int `json:"attached_pic"`
			}
		}
	}
	if err := json.Unmarshal(out, &header); err != nil {
		return avInfo{}, errorf("unreadable media: %s", err)
	}
	info := avInfo{video: -1, audio: -1, duration: number(header.Format.Duration), rate: "25"}
	longest := 0.0
	for _, s := range header.Streams {
		longest = max(longest, number(s.Duration))
		switch {
		case s.CodecType == "audio" && info.audio < 0:
			info.audio, info.audioKnown = s.Index, s.CodecName != "" && s.CodecName != "unknown"
		case s.CodecType == "video" && s.Disposition.AttachedPic == 0 && info.video < 0:
			info.video, info.width, info.height = s.Index, s.Width, s.Height
			average := number(s.AvgFrameRate)
			if info.fps = average; average == 0 {
				info.fps = number(s.RFrameRate)
			}
			if average > maxFPS {
				info.rate = strconv.Itoa(maxFPS)
			} else if average > 0 {
				info.rate = s.AvgFrameRate
			}
		}
	}
	if info.duration == 0 {
		info.duration = longest
	}
	return info, nil
}

// number reads ffprobe's "12.5" or "30000/1001"; what is not a positive number is 0.
func number(s string) float64 {
	top, bottom, ratio := strings.Cut(s, "/")
	v, _ := strconv.ParseFloat(top, 64)
	if ratio {
		d, _ := strconv.ParseFloat(bottom, 64)
		v /= d
	}
	if !(v > 0) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// seekable tells whether a seek to the middle of the video lands past its first quarter.
func seekable(ctx context.Context, path string, info avInfo) bool {
	out, err := ffprobe(ctx, path, "-select_streams", strconv.Itoa(info.video), "-read_intervals", seconds(info.duration/2)+"%+#1",
		"-show_entries", "packet=pts_time", "-of", "csv=p=0")
	return err == nil && number(strings.Trim(strings.TrimSpace(string(out)), ",")) >= info.duration/4
}

func seconds(v float64) string { return strconv.FormatFloat(v, 'f', 6, 64) }

func ffprobe(ctx context.Context, path string, args ...string) ([]byte, error) {
	_, program, err := avPrograms()
	if err != nil {
		return nil, err
	}
	args = append(append([]string{"-hide_banner", "-v", "level+error"}, avInput(path)...), args...)
	out, log, err := runAV(ctx, avProbeTime, program, args)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, errorf("unreadable media: %s", lastError(log, path))
	}
	return out, err
}

// avInput names the input so that nothing but this local file is opened, whatever the file says.
func avInput(path string) []string {
	return []string{"-protocol_whitelist", "file", "-format_whitelist", avFormats, "-i", "file:" + path}
}

type avCut struct {
	// data is nil when the window holds nothing that can be decoded.
	data    []byte
	decoded int
	damage  string
}

// cutWindow encodes a window anew: H.264 at most 480 pixels high, sound as mono AAC of 64 kb/s. left is the work
// that decoding its frames may still take.
func cutWindow(ctx context.Context, path string, w avWindow, info avInfo, kind Kind, left float64) (avCut, error) {
	program, _, err := avPrograms()
	if err != nil {
		return avCut{}, err
	}
	dir, err := os.MkdirTemp("", "hs-kb-")
	if err != nil {
		return avCut{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	clip := filepath.Join(dir, "clip.mp4")

	args := []string{"-nostdin", "-hide_banner", "-nostats", "-v", "level+verbose", "-max_error_rate", "1", "-filter_threads", "1", "-threads", avThreads}
	length := seconds(w.end - w.start)
	var output []string
	if kind == KindVideo {
		// Frames before the window are cut off by the filter, not by ffmpeg, so that end_frame counts them too.
		filter := "trim=start=0:end=" + length + ",scale=w='max(2,2*round(iw*oh/ih/2))':h='max(2,2*trunc(min(480,ih)/2))',format=yuv420p"
		if !math.IsInf(left, 1) {
			filter = fmt.Sprintf("trim=end_frame=%.0f,", math.Floor(left/frameWork(info.width, info.height))+1) + filter
			args = append(args, "-max_pixels", strconv.Itoa(max(2*info.width*info.height, 1_000_000)))
		}
		output = append(output, "-map", "0:"+strconv.Itoa(info.video), "-vf", filter, "-r", info.rate,
			"-c:v", "libx264", "-preset", "veryfast", "-crf", "28")
	}
	if info.audio >= 0 && (kind == KindAudio || info.audioKnown) {
		output = append(output, "-map", "0:"+strconv.Itoa(info.audio), "-af", "atrim=start=0:end="+length, "-ac", "1", "-c:a", "aac", "-b:a", "64k")
	}
	args = append(append(args, "-noaccurate_seek", "-ss", seconds(w.start)), avInput(path)...)
	args = append(append(args, output...), "-map_metadata", "-1", "-map_chapters", "-1", "-threads", avThreads, "-movflags", "+faststart", "-f", "mp4", "-y", clip)

	limit := avCutTime + time.Duration(info.duration*float64(time.Second))
	_, log, err := runAV(ctx, limit, program, args)
	c := avCut{decoded: sumOf(framesDecoded, log)}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		if strings.Contains(log, "No space left on device") {
			return avCut{}, errors.New("ffmpeg could not write a window: no space left on device")
		}
		c.damage = lastError(log, path)
		return c, nil
	case err != nil:
		return avCut{}, err
	case sumOf(packetsMuxed, log) == 0:
		return c, nil
	}
	c.data, err = os.ReadFile(clip)
	return c, err
}

func sumOf(count *regexp.Regexp, log string) int {
	sum := 0
	for _, m := range count.FindAllStringSubmatch(log, -1) {
		n, _ := strconv.Atoi(m[1])
		sum += n
	}
	return sum
}

// lastError is the last error ffmpeg wrote, without the name of the temporary file.
func lastError(log, path string) string {
	found := "ffmpeg failed without a message"
	for line := range strings.Lines(log) {
		if !strings.Contains(line, "[error]") && !strings.Contains(line, "[fatal]") {
			continue
		}
		line = strings.TrimSpace(logPrefix.ReplaceAllString(line, ""))
		line = strings.ReplaceAll(strings.ReplaceAll(line, "file:"+path+": ", ""), path, "the file")
		if line != "" {
			found = strings.ToValidUTF8(line, "\uFFFD")
		}
	}
	return found
}

// tail keeps the end of what is written to it.
type tail struct{ buf []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*avLogTail {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-avLogTail:]...)
	}
	return len(p), nil
}

// runAV runs a program within limit and one of the slots. The program does not see the server's environment, which
// holds its keys.
func runAV(ctx context.Context, limit time.Duration, program string, args []string) ([]byte, string, error) {
	select {
	case avSlots <- struct{}{}:
		defer func() { <-avSlots }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	timed, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(timed, program, args...) //nolint:gosec // the arguments are built above, without a shell
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = []string{}
	for _, name := range []string{"PATH", "LD_LIBRARY_PATH", "TMPDIR"} {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	var stdout bytes.Buffer
	var stderr tail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case timed.Err() != nil:
		return nil, "", errorf("reading the media took longer than %s", spanText(limit.Seconds()))
	}
	return stdout.Bytes(), string(stderr.buf), err
}
