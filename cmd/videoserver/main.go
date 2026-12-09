package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"videoserver/internal/media"
	"videoserver/internal/playback"
	"videoserver/internal/server"
)

func toolPath(name string) (string, error) {
	if name == "ffmpeg" || name == "ffprobe" {
		exe, err := os.Executable()
		if err == nil {
			if path, err := exec.LookPath(filepath.Join(filepath.Dir(exe), name)); err == nil {
				return path, nil
			}
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("cannot locate %q: %w", name, err)
	}
	return filepath.Abs(path)
}

func run() error {
	dir := flag.String("media", "", "folder containing your videos")
	address := flag.String("listen", ":8090", "HTTP listen address")
	encoder := flag.String("ffmpeg", "ffmpeg", "path to ffmpeg")
	prober := flag.String("ffprobe", "ffprobe", "path to ffprobe")
	idle := flag.Duration("idle-timeout", 90*time.Second, "reclaim inactive sessions after this interval")
	flag.Parse()
	if *dir == "" || *idle < time.Second {
		return errors.New("supply -media and an idle timeout of at least 1s")
	}
	lib, err := media.NewLibrary(*dir)
	if err != nil {
		return fmt.Errorf("open media directory: %w", err)
	}
	ffmpeg, err := toolPath(*encoder)
	if err != nil {
		return err
	}
	ffprobe, err := toolPath(*prober)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	defer listener.Close()
	player, err := playback.New(ffmpeg, *idle)
	if err != nil {
		return err
	}
	defer player.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go player.Reap(ctx)
	srv := &http.Server{Handler: server.Handler(lib, player, ffprobe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	log.Printf("VideoServer listening on %s, media folder %s", listener.Addr(), *dir)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		return srv.Shutdown(shutdown)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
