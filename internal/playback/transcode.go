package playback

import (
	"strconv"
	"videoserver/internal/media"
)

func arguments(path string, src media.Source, start float64, opts Options) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-protocol_whitelist", "file", "-readrate", "1", "-readrate_initial_burst", "3", "-ss", strconv.FormatFloat(start, 'f', 6, 64), "-i", path, "-map", "0:" + strconv.Itoa(src.Video.Index)}
	if src.Audio != nil {
		args = append(args, "-map", "0:"+strconv.Itoa(src.Audio.Index))
		switch {
		case opts.Original && !opts.Stereo && (src.Audio.Codec == "eac3" || src.Audio.Codec == "ac3"):
			args = append(args, "-c:a", "copy")
		case opts.Original && !opts.Stereo && src.Audio.Channels > 2:
			args = append(args, "-c:a", "aac", "-ac", strconv.Itoa(min(6, src.Audio.Channels)), "-ar", "48000", "-b:a", "512k")
		default:
			args = append(args, "-c:a", "aac", "-ac", "2", "-ar", "48000", "-b:a", "160k")
		}
	}
	filter := "scale=w='min(1920,iw)':h='min(1080,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2"
	encoding := []string{"-preset", "veryfast", "-level:v", "4.1", "-fpsmax", "30", "-crf", "21", "-maxrate", "10M", "-bufsize", "20M"}
	if opts.Original {
		filter = "scale=w='min(3840,iw)':h='min(2160,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2"
		encoding = []string{"-preset", "superfast", "-fpsmax", "60", "-crf", "18", "-maxrate", "45M", "-bufsize", "90M"}
	}
	if src.Video.HDR() {
		filter += ",zscale=transfer=linear:npl=100,format=gbrpf32le,zscale=primaries=bt709,tonemap=tonemap=hable,zscale=transfer=bt709:matrix=bt709:range=limited"
	}
	args = append(args, "-sn", "-dn", "-vf", filter+",format=yuv420p", "-c:v", "libx264", "-profile:v", "high")
	args = append(args, encoding...)
	return append(args, "-force_key_frames", "expr:gte(t,n_forced*2)", "-sc_threshold", "0",
		"-f", "hls", "-hls_time", "2", "-hls_list_size", "12", "-hls_delete_threshold", "3", "-hls_flags", "delete_segments+independent_segments+temp_file+program_date_time", "-hls_segment_filename", "seg%09d.ts", "index.m3u8")
}
