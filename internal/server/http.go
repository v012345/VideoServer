package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"regexp"
	"sync"
	"time"

	"videoserver/internal/media"
	"videoserver/internal/playback"
)

type api struct {
	lib      *media.Library
	player   *playback.Manager
	probe    string
	creating sync.Mutex
}

func Handler(lib *media.Library, player *playback.Manager, probe string) http.Handler {
	a := &api{lib: lib, player: player, probe: probe}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/videos", a.list)
	mux.HandleFunc("POST /api/playback", a.start)
	mux.HandleFunc("DELETE /api/playback/{id}", func(w http.ResponseWriter, r *http.Request) {
		player.Stop(r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /stream/{id}/{name}", a.stream)
	return mux
}

func jsonReply(w http.ResponseWriter, code int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	return json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, code int, msg string) {
	jsonReply(w, code, map[string]string{"error": msg})
}

func (a *api) list(w http.ResponseWriter, r *http.Request) {
	items, err := a.lib.Refresh()
	if err != nil {
		log.Print(err)
		problem(w, 500, "cannot read media directory")
		return
	}
	jsonReply(w, 200, items)
}

func (a *api) start(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string  `json:"videoId"`
		Start   float64 `json:"startSeconds"`
		Force   bool    `json:"forceTranscode"`
		Quality string  `json:"quality"`
		Stereo  bool    `json:"stereoFallback"`
	}
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	body.DisallowUnknownFields()
	if body.Decode(&req) != nil || body.Decode(&struct{}{}) != io.EOF || req.ID == "" || req.Start < 0 || math.IsInf(req.Start, 0) || math.IsNaN(req.Start) {
		problem(w, 400, "expected videoId and optional nonnegative startSeconds / forceTranscode")
		return
	}
	if req.Quality != "" && req.Quality != "original" {
		problem(w, 400, "unknown playback quality")
		return
	}
	if !a.creating.TryLock() {
		problem(w, 409, "another session is being prepared")
		return
	}
	defer a.creating.Unlock()
	v, ok := a.lib.Get(req.ID)
	if !ok {
		problem(w, 404, "video not found")
		return
	}
	src, err := media.Probe(r.Context(), a.probe, v.Path)
	if err != nil {
		log.Print(err)
		problem(w, 422, "cannot read video tracks or duration")
		return
	}
	if req.Start >= src.Duration {
		problem(w, 400, "startSeconds must be before the end of the video")
		return
	}
	opts := playback.Options{Original: req.Quality == "original", Force: req.Force || req.Stereo, Stereo: req.Stereo}
	result, err := a.player.Start(r.Context(), v, src, req.Start, opts)
	if err != nil {
		log.Print(err)
		problem(w, 503, "could not prepare playback; check server log")
		return
	}
	if err = jsonReply(w, 201, result); err != nil {
		a.player.Stop(result.ID)
	}
}

var segment = regexp.MustCompile(`^seg[0-9]{9}\.ts$`)

func (a *api) stream(w http.ResponseWriter, r *http.Request) {
	id, name := r.PathValue("id"), r.PathValue("name")
	if name == "original" {
		f, mime, release, err := a.player.Original(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer release()
		info, err := f.Stat()
		if err != nil {
			problem(w, 500, "media unavailable")
			return
		}
		w.Header().Set("Content-Type", mime)
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	manifest := name == "index.m3u8"
	if !manifest && !segment.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	data, err := a.player.Asset(id, name)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, playback.ErrReplaced) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Print(err)
		problem(w, 503, "stream unavailable")
		return
	}
	if manifest {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Cache-Control", "private, max-age=60")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
