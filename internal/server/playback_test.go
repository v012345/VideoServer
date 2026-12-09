package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"videoserver/internal/media"
	"videoserver/internal/playback"
	"videoserver/internal/server"
)

// Exercises the HTTP contract with real codecs. Keep this runnable on a clean
// checkout while allowing Go-only environments to run the rest of the suite.
func TestPlayback(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	dir := t.TempDir()
	encode := func(args ...string) {
		t.Helper()
		out, err := exec.Command(ffmpeg, append([]string{"-v", "error", "-nostdin"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("ffmpeg: %v: %s", err, out)
		}
	}
	mp4 := filepath.Join(dir, "电影.mp4")
	mkv := filepath.Join(dir, "电影.mkv")
	// The second half is red, so a seek test can check the actual picture.
	encode("-f", "lavfi", "-i", "color=blue:s=320x180:r=24:d=7", "-f", "lavfi", "-i", "color=red:s=320x180:r=24:d=7",
		"-f", "lavfi", "-i", "sine=frequency=400:duration=14", "-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0[v]", "-map", "[v]", "-map", "2:a",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", mp4)
	encode("-i", mp4, "-c", "copy", mkv)
	lib, err := media.NewLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := playback.New(ffmpeg, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go manager.Reap(ctx)
	host := httptest.NewServer(server.Handler(lib, manager, ffprobe))
	defer host.Close()
	request := func(method, path, body, rangeHeader string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, host.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		res, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: status %d want %d: %s (%v)", method, path, res.StatusCode, want, b, err)
		}
		return b
	}
	var videos []media.Video
	if err = json.Unmarshal(request("GET", "/api/videos", "", "", 200), &videos); err != nil || len(videos) != 2 {
		t.Fatalf("list: %v %+v", err, videos)
	}
	ids := map[string]string{}
	for _, v := range videos {
		ids[filepath.Ext(v.Name)] = v.ID
	}
	start := func(ext string, seconds int, force bool) playback.Result {
		t.Helper()
		var result playback.Result
		body := fmt.Sprintf(`{"videoId":%q,"startSeconds":%d,"forceTranscode":%t}`, ids[ext], seconds, force)
		if err := json.Unmarshal(request("POST", "/api/playback", body, "", 201), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	direct := start(".mp4", 0, false)
	if direct.Mode != "direct" || direct.Duration < 13.9 {
		t.Fatalf("direct: %+v", direct)
	}
	if b := request("GET", direct.URL, "", "bytes=8-15", 206); len(b) != 8 {
		t.Fatalf("range length %d", len(b))
	}
	var original playback.Result
	body := fmt.Sprintf(`{"videoId":%q,"quality":"original"}`, ids[".mkv"])
	if err := json.Unmarshal(request("POST", "/api/playback", body, "", 201), &original); err != nil {
		t.Fatal(err)
	}
	if original.Mode != "direct" || original.MIME != "video/x-matroska" || !original.HasAudio {
		t.Fatalf("original Matroska: %+v", original)
	}
	res, err := host.Client().Head(host.URL + original.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Content-Type") != original.MIME {
		t.Fatalf("original Content-Type %q", res.Header.Get("Content-Type"))
	}
	if b := request("GET", original.URL, "", "bytes=0-3", 206); !bytes.Equal(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		t.Fatalf("expected original EBML header, got %x", b)
	}
	first := start(".mp4", 0, true)
	if first.Mode != "hls" {
		t.Fatalf("force transcode: %+v", first)
	}
	request("GET", direct.URL, "", "", 404)
	manifest := request("GET", first.URL, "", "", 200)
	if !bytes.Contains(manifest, []byte("#EXTINF:")) {
		t.Fatal("no media in first playlist")
	}
	seek := start(".mkv", 11, false)
	if seek.Mode != "hls" || seek.Start != 11 || seek.ProgramStart == "" {
		t.Fatalf("seek: %+v", seek)
	}
	request("DELETE", "/api/playback/"+first.ID, "", "", 204)
	request("GET", first.URL, "", "", 404)
	playlist := string(request("GET", seek.URL, "", "", 200))
	var firstSegment string
	for _, line := range strings.Fields(playlist) {
		if strings.HasSuffix(line, ".ts") {
			firstSegment = line
			break
		}
	}
	if firstSegment == "" {
		t.Fatal(playlist)
	}
	asset := strings.TrimSuffix(seek.URL, "index.m3u8") + firstSegment
	block := request("GET", asset, "", "", 200)
	decode := exec.Command(ffmpeg, "-v", "error", "-i", "pipe:0", "-frames:v", "1", "-vf", "scale=1:1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
	decode.Stdin = bytes.NewReader(block)
	pixel, err := decode.Output()
	if err != nil || len(pixel) != 3 || pixel[0] < 180 || pixel[2] > 60 {
		t.Fatalf("expected red frame after seek, got %v (%v)", pixel, err)
	}
	request("DELETE", "/api/playback/"+seek.ID, "", "", 204)
	request("GET", asset, "", "", 404)
	idle := start(".mp4", 0, false)
	time.Sleep(3200 * time.Millisecond)
	request("GET", idle.URL, "", "", 404)
}
