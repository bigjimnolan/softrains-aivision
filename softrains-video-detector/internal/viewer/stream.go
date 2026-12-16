package viewer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"softrains-video-detector/internal/config"
)

const mjpegBoundary = "softrainsframe"

// StreamServer hosts the split-screen Viewer output directly from this machine over HTTP:
//   - GET <path> (default /stream): live multipart/x-mixed-replace MJPEG stream (browsers, VLC, Frigate, go2rtc, Home Assistant)
//   - GET /snapshot.jpg:            latest single JPEG frame of the split-screen grid
//   - GET /:                        minimal fullscreen HTML page embedding the live stream
//   - GET /healthz:                 JSON status & active client count
//
// It relies solely on Viewer.Compose() and pure Go stdlib, so it works identically in desktop and headless builds.
type StreamServer struct {
	viewer     *Viewer
	cfg        config.StreamConfig
	listenAddr string
	streamPath string

	cacheMu    sync.Mutex
	cachedJPEG []byte

	clients atomic.Int64
	srv     *http.Server
	ln      net.Listener
	lnMu    sync.RWMutex
	stopCh  chan struct{}
	stopMu  sync.Mutex
}

// NewStreamServer constructs an HTTP MJPEG StreamServer backed by v.
func NewStreamServer(v *Viewer, cfg config.StreamConfig) (*StreamServer, error) {
	if v == nil {
		return nil, fmt.Errorf("viewer is required for stream server")
	}
	if cfg.FPS <= 0 {
		cfg.FPS = config.DefaultStreamFPS
	}
	if cfg.JPEGQuality <= 0 || cfg.JPEGQuality > 100 {
		cfg.JPEGQuality = config.DefaultStreamJPEGQuality
	}
	streamPath := strings.TrimSpace(cfg.Path)
	if streamPath == "" {
		streamPath = config.DefaultStreamPath
	}
	if !strings.HasPrefix(streamPath, "/") {
		streamPath = "/" + streamPath
	}

	s := &StreamServer{
		viewer:     v,
		cfg:        cfg,
		listenAddr: cfg.EffectiveListenAddr(),
		streamPath: streamPath,
		stopCh:     make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc(streamPath, s.handleMJPEG)
	if streamPath != "/mjpeg" {
		mux.HandleFunc("/mjpeg", s.handleMJPEG)
	}
	mux.HandleFunc("/snapshot.jpg", s.handleSnapshot)
	mux.HandleFunc("/healthz", s.handleHealth)

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s, nil
}

// ListenAddr returns the configured listen address (or actual bound address once listening).
func (s *StreamServer) ListenAddr() string {
	s.lnMu.RLock()
	defer s.lnMu.RUnlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.listenAddr
}

// StreamPath returns the HTTP path serving the live MJPEG stream (e.g. "/stream").
func (s *StreamServer) StreamPath() string {
	return s.streamPath
}

// Dimensions returns the output JPEG stream dimensions.
func (s *StreamServer) Dimensions() (int, int) {
	if s.cfg.Width > 0 && s.cfg.Height > 0 {
		return s.cfg.Width, s.cfg.Height
	}
	return s.viewer.cfg.Width, s.viewer.cfg.Height
}

// Start binds the TCP listener immediately (returning an error fast if the port is unavailable)
// and begins serving in the background until ctx is cancelled.
func (s *StreamServer) Start(ctx context.Context) (<-chan error, error) {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen stream server on %s: %w", s.listenAddr, err)
	}

	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		<-ctx.Done()
		s.signalStop()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutdownCtx)
	}()

	go func() {
		err := s.srv.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			errCh <- err
		} else {
			errCh <- nil
		}
		close(errCh)
	}()

	return errCh, nil
}

func (s *StreamServer) signalStop() {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *StreamServer) latestJPEG(now time.Time) ([]byte, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	if len(s.cachedJPEG) > 0 && !s.viewer.needsRedraw(now) {
		return s.cachedJPEG, nil
	}

	canvas := s.viewer.Compose(now)
	img := canvas
	if s.cfg.Width > 0 && s.cfg.Height > 0 && (s.cfg.Width != canvas.Bounds().Dx() || s.cfg.Height != canvas.Bounds().Dy()) {
		img, _ = fitImageToTileArea(canvas, s.cfg.Width, s.cfg.Height)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: s.cfg.JPEGQuality}); err != nil {
		return nil, err
	}
	s.cachedJPEG = buf.Bytes()
	return s.cachedJPEG, nil
}

func (s *StreamServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>%s</title>
<style>
  html, body { margin: 0; padding: 0; width: 100%%; height: 100%%; background: #000; overflow: hidden; display: flex; align-items: center; justify-content: center; }
  img { max-width: 100%%; max-height: 100%%; object-fit: contain; display: block; }
</style>
</head>
<body>
  <img src="%s" alt="SoftRains Detection Stream">
</body>
</html>
`, s.viewer.cfg.WindowTitle, s.streamPath)
}

func (s *StreamServer) handleSnapshot(w http.ResponseWriter, _ *http.Request) {
	frame, err := s.latestJPEG(time.Now())
	if err != nil {
		http.Error(w, fmt.Sprintf("encode frame: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(frame)))
	_, _ = w.Write(frame)
}

func (s *StreamServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	width, height := s.Dimensions()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "ok",
		"clients":     s.clients.Load(),
		"fps":         s.cfg.FPS,
		"width":       width,
		"height":      height,
		"stream_path": s.streamPath,
	})
}

func (s *StreamServer) handleMJPEG(w http.ResponseWriter, r *http.Request) {
	flusher, _ := w.(http.Flusher)

	w.Header().Set("Content-Type", fmt.Sprintf("multipart/x-mixed-replace; boundary=%s", mjpegBoundary))
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, pre-check=0, post-check=0, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Connection", "close")

	s.clients.Add(1)
	defer s.clients.Add(-1)

	writePart := func() error {
		frame, err := s.latestJPEG(time.Now())
		if err != nil {
			return err
		}
		header := fmt.Sprintf("--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", mjpegBoundary, len(frame))
		if _, err := w.Write([]byte(header)); err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		if _, err := w.Write([]byte("\r\n")); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	// Send an immediate frame on connect so clients render right away.
	if err := writePart(); err != nil {
		return
	}

	interval := time.Second / time.Duration(s.cfg.FPS)
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	reqCtx := r.Context()
	for {
		select {
		case <-reqCtx.Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			if err := writePart(); err != nil {
				return
			}
		}
	}
}
