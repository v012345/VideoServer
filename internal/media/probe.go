package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Track struct {
	Index                          int
	Codec                          string `json:"codec_name"`
	Type                           string `json:"codec_type"`
	Width, Height, Level, Channels int
	Profile                        string
	Pixels                         string `json:"pix_fmt"`
	Rate                           string `json:"avg_frame_rate"`
	Transfer                       string `json:"color_transfer"`
	Disposition                    struct {
		Attached int `json:"attached_pic"`
	}
}

type Source struct {
	Duration     float64
	Video        Track
	Audio        *Track
	Direct       bool
	OriginalMIME string
}

func (t Track) HDR() bool { return t.Transfer == "smpte2084" || t.Transfer == "arib-std-b67" }

func (t Track) compatible() bool {
	n, d, ok := strings.Cut(t.Rate, "/")
	num, e1 := strconv.ParseFloat(n, 64)
	den, e2 := strconv.ParseFloat(d, 64)
	return ok && e1 == nil && e2 == nil && den > 0 && num > 0 && num/den <= 30.01 &&
		t.Codec == "h264" && t.Pixels == "yuv420p" && t.Width > 0 && t.Width <= 1920 &&
		t.Height > 0 && t.Height <= 1080 && t.Level > 0 && t.Level <= 41 && !t.HDR()
}

func Probe(ctx context.Context, bin, path string) (Source, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-v", "error", "-protocol_whitelist", "file",
		"-show_entries", "format=duration,format_name:stream=index,codec_type,codec_name,profile,level,width,height,pix_fmt,channels,avg_frame_rate,color_transfer:stream_disposition=attached_pic",
		"-of", "json", path).Output()
	if err != nil {
		return Source{}, fmt.Errorf("probe media: %w", err)
	}
	var result struct {
		Format struct {
			Duration string
			Name     string `json:"format_name"`
		}
		Streams []Track
	}
	if err = json.Unmarshal(out, &result); err != nil {
		return Source{}, err
	}
	duration, err := strconv.ParseFloat(result.Format.Duration, 64)
	if err != nil || duration <= 0 || math.IsInf(duration, 0) || math.IsNaN(duration) {
		return Source{}, errors.New("media duration unavailable")
	}
	s := Source{Duration: duration}
	switch {
	case strings.Contains(result.Format.Name, "matroska"):
		s.OriginalMIME = "video/x-matroska"
	case strings.Contains(result.Format.Name, "mp4"):
		s.OriginalMIME = "video/mp4"
	}
	for i := range result.Streams {
		t := &result.Streams[i]
		if t.Type == "video" && t.Disposition.Attached == 0 && s.Video.Type == "" {
			s.Video = *t
		}
		if t.Type == "audio" && s.Audio == nil {
			s.Audio = t
		}
	}
	if s.Video.Type == "" {
		return Source{}, errors.New("no video track")
	}
	audioOK := s.Audio == nil || (s.Audio.Codec == "aac" && s.Audio.Profile == "LC" && s.Audio.Channels > 0 && s.Audio.Channels <= 2)
	s.Direct = strings.EqualFold(filepath.Ext(path), ".mp4") && strings.Contains(result.Format.Name, "mp4") && s.Video.compatible() && audioOK && len(result.Streams) <= 2 && (s.Audio != nil || len(result.Streams) == 1)
	return s, nil
}
