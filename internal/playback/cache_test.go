package playback

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"videoserver/internal/media"
)

func TestRollingCacheAndHDR(t *testing.T) {
	if testing.Short() {
		t.Skip("observes a full HLS window in real time")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	path := filepath.Join(t.TempDir(), "hdr.mkv")
	cmd := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=48", "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "pools=1:log-level=error:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc", "-pix_fmt", "yuv420p10le",
		"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src, err := media.Probe(ctx, ffprobe, path)
	if err != nil || !src.Video.HDR() {
		t.Fatalf("input: %+v %v", src, err)
	}
	m, err := New(ffmpeg, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	go m.Reap(ctx)
	started := time.Now()
	s, err := m.Start(ctx, media.Video{Path: path}, src, 0, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first playlist in %s", time.Since(started).Round(time.Millisecond))
	dir := filepath.Join(m.root, s.ID)
	first := filepath.Join(dir, "seg000000000.ts")
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "stream=codec_name,color_transfer,color_space,color_primaries,pix_fmt", "-of", "json", first).Output()
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Streams []struct {
			Codec     string `json:"codec_name"`
			Pixels    string `json:"pix_fmt"`
			Transfer  string `json:"color_transfer"`
			Space     string `json:"color_space"`
			Primaries string `json:"color_primaries"`
		}
	}
	if err = json.Unmarshal(out, &output); err != nil || len(output.Streams) != 1 {
		t.Fatalf("invalid output streams: %s", out)
	}
	v := output.Streams[0]
	if v.Codec != "h264" || v.Pixels != "yuv420p" || v.Transfer != "bt709" || v.Space != "bt709" || v.Primaries != "bt709" {
		t.Fatalf("output format: %s", out)
	}
	deadline := time.Now().Add(45 * time.Second)
	for {
		p, err := m.Asset(s.ID, "index.m3u8")
		if err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(first)
		if os.IsNotExist(statErr) && strings.Count(string(p), "#EXTINF:") == 12 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("oldest segment not recycled: %s", p)
		}
		time.Sleep(500 * time.Millisecond)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.ts"))
	if err != nil || len(files) > 16 {
		t.Fatalf("cache size %d: %v", len(files), err)
	}
	t.Logf("%d published segments on disk with a 12-entry window", len(files))
	// Reaping waits for FFmpeg before deleting the session directory on Windows.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("idle transcode cache was not removed")
}
