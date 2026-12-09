package media

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Video struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	RelativePath string `json:"relativePath"`
	Size         int64  `json:"size"`
	Path         string `json:"-"`
}

type Library struct {
	root string
	mu   sync.RWMutex
	byID map[string]Video
}

func NewLibrary(dir string) (*Library, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("media path must be a directory")
	}
	l := &Library{root: root}
	_, err = l.Refresh()
	return l, err
}

func (l *Library) Refresh() ([]Video, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	items := []Video{}
	index := make(map[string]Video)
	err := filepath.WalkDir(l.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".mp4", ".m4v", ".mov", ".mkv", ".webm", ".avi", ".wmv", ".asf", ".flv", ".mpg", ".mpeg", ".vob", ".ts", ".m2ts", ".mts", ".ogv", ".3gp", ".rm", ".rmvb", ".divx", ".mxf", ".iso":
		default:
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(l.root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		hash := sha256.Sum256([]byte(rel))
		v := Video{ID: hex.EncodeToString(hash[:16]), Name: d.Name(), RelativePath: rel, Size: info.Size(), Path: path}
		items = append(items, v)
		index[v.ID] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	l.byID = index
	return items, nil
}

func (l *Library) Get(id string) (Video, bool) {
	l.mu.RLock()
	v, ok := l.byID[id]
	l.mu.RUnlock()
	if !ok {
		return Video{}, false
	}
	// Recheck entries that may have changed since the last scan.
	resolved, err := filepath.EvalSymlinks(v.Path)
	if err != nil {
		return Video{}, false
	}
	rel, err := filepath.Rel(l.root, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return Video{}, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return Video{}, false
	}
	v.Path = resolved
	v.Size = info.Size()
	return v, true
}
