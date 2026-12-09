package playback

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"videoserver/internal/media"
)

var ErrReplaced = errors.New("playback session replaced")

type Result struct {
	MIME         string  `json:"mimeType"`
	HasAudio     bool    `json:"hasAudio"`
	ID           string  `json:"sessionId"`
	Mode         string  `json:"mode"`
	URL          string  `json:"url"`
	Duration     float64 `json:"durationSeconds"`
	Start        float64 `json:"startSeconds"`
	ProgramStart string  `json:"programStart,omitempty"`
}

type session struct {
	Result
	path, dir string
	last      time.Time
	readers   int
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	err       error // Written before done closes.
}

type Options struct {
	Original bool
	Force    bool
	Stereo   bool
}

type Manager struct {
	mu        sync.Mutex
	current   *session
	bin, root string
	idle      time.Duration
	closed    bool
}

func New(bin string, idle time.Duration) (*Manager, error) {
	root, err := os.MkdirTemp("", "videoserver-")
	if err != nil {
		return nil, err
	}
	return &Manager{bin: bin, root: root, idle: idle}, nil
}

func (m *Manager) stopLocked() {
	s := m.current
	if s == nil {
		return
	}
	m.current = nil
	s.cancel()
	if s.done != nil {
		<-s.done
	}
	if s.dir != "" {
		if err := os.RemoveAll(s.dir); err != nil {
			log.Printf("clean session cache: %v", err)
		}
	}
}

func (m *Manager) Stop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != nil && m.current.ID == id {
		m.stopLocked()
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.stopLocked()
	if err := os.RemoveAll(m.root); err != nil {
		log.Printf("clean server cache: %v", err)
	}
}

func (m *Manager) Reap(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.Lock()
			if s := m.current; s != nil && s.readers == 0 && time.Since(s.last) > m.idle {
				m.stopLocked()
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) install(s *session, src media.Source, opts Options) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("server shutting down")
	}
	m.stopLocked()
	s.last = time.Now()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if s.Mode == "hls" {
		s.dir = filepath.Join(m.root, s.ID)
		if err := os.Mkdir(s.dir, 0700); err != nil {
			s.cancel()
			return err
		}
		cmd := exec.CommandContext(s.ctx, m.bin, arguments(s.path, src, s.Start, opts)...)
		cmd.Dir = s.dir
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			s.cancel()
			os.RemoveAll(s.dir)
			return err
		}
		s.done = make(chan struct{})
		go func() { s.err = cmd.Wait(); close(s.done) }()
	}
	m.current = s
	return nil
}

func (m *Manager) Start(ctx context.Context, v media.Video, src media.Source, start float64, opts Options) (Result, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Result{}, err
	}
	id := hex.EncodeToString(nonce[:])
	canPlayOriginal := src.Direct || (opts.Original && src.OriginalMIME != "")
	transcode := opts.Force || !canPlayOriginal
	s := &session{Result: Result{ID: id, Mode: "direct", URL: "/stream/" + id + "/original", Duration: src.Duration, Start: start}, path: v.Path}
	s.MIME = src.OriginalMIME
	s.HasAudio = src.Audio != nil
	if transcode {
		s.Mode = "hls"
		s.MIME = "application/vnd.apple.mpegurl"
		s.URL = "/stream/" + id + "/index.m3u8"
	}
	if err := m.install(s, src, opts); err != nil {
		return Result{}, err
	}
	// Keep the response private until FFmpeg publishes the first complete segment.
	result := s.Result
	if transcode {
		playlist, err := m.waitReady(ctx, s)
		if err != nil {
			m.Stop(id)
			return Result{}, err
		}
		for _, line := range strings.Split(string(playlist), "\n") {
			if value, ok := strings.CutPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:"); ok {
				result.ProgramStart = strings.TrimSpace(value)
				break
			}
		}
	}
	return result, nil
}

func (m *Manager) waitReady(ctx context.Context, s *session) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	for {
		data, err := m.Asset(s.ID, "index.m3u8")
		if err == nil {
			return data, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		case <-s.done:
			// A very short film may publish its entire playlist before this poll.
			if data, err = m.Asset(s.ID, "index.m3u8"); err == nil {
				return data, nil
			}
			if errors.Is(err, ErrReplaced) {
				return nil, err
			}
			return nil, fmt.Errorf("encoder ended before first segment: %v", s.err)
		}
	}
}

// Asset reads only names validated by the HTTP layer. Holding the lock during
// the local read lets Windows remove the directory immediately on replacement.
func (m *Manager) Asset(id, name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.current
	if s == nil || s.ID != id {
		return nil, ErrReplaced
	}
	if s.Mode != "hls" {
		return nil, os.ErrNotExist
	}
	s.last = time.Now()
	select {
	case <-s.done:
		if s.err != nil {
			return nil, fmt.Errorf("encoder failed: %w", s.err)
		}
	default:
	}
	return os.ReadFile(filepath.Join(s.dir, name))
}

func (m *Manager) Original(id string) (*os.File, string, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.current
	if s == nil || s.ID != id || s.Mode != "direct" {
		return nil, "", nil, os.ErrNotExist
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, "", nil, err
	}
	stopClose := context.AfterFunc(s.ctx, func() { f.Close() })
	s.last = time.Now()
	s.readers++
	return f, s.MIME, func() {
		stopClose()
		f.Close()
		m.mu.Lock()
		defer m.mu.Unlock()
		s.readers--
		s.last = time.Now()
	}, nil
}
