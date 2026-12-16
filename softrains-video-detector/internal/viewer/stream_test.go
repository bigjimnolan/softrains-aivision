package viewer

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"softrains-video-detector/internal/config"
	"softrains-video-detector/internal/discovery"
)

func TestStreamServerEndpointsAndMJPEG(t *testing.T) {
	v := New(config.ViewerConfig{
		WindowTitle: "Test Viewer",
		Width:       320,
		Height:      180,
	}, []discovery.Camera{
		{IP: "192.168.68.55", Name: "Driveway"},
		{IP: "192.168.68.114", Name: "FrontYard"},
	})

	srv, err := NewStreamServer(v, config.StreamConfig{
		Enabled:     true,
		ListenAddr:  "127.0.0.1:0",
		Path:        "/stream",
		FPS:         10,
		JPEGQuality: 80,
	})
	if err != nil {
		t.Fatalf("NewStreamServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	baseURL := "http://" + srv.ListenAddr()

	// 1. Index HTML page embeds the stream path.
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	htmlBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(htmlBody), `src="/stream"`) {
		t.Fatalf("unexpected GET / response: status=%d body=%q", resp.StatusCode, string(htmlBody))
	}

	// 2. Snapshot endpoint returns a valid JPEG with expected dimensions.
	snapResp, err := http.Get(baseURL + "/snapshot.jpg")
	if err != nil {
		t.Fatalf("GET /snapshot.jpg: %v", err)
	}
	snapBytes, _ := io.ReadAll(snapResp.Body)
	snapResp.Body.Close()
	if snapResp.StatusCode != http.StatusOK || snapResp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("unexpected /snapshot.jpg headers: status=%d ct=%q", snapResp.StatusCode, snapResp.Header.Get("Content-Type"))
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(snapBytes))
	if err != nil || cfg.Width != 320 || cfg.Height != 180 {
		t.Fatalf("invalid snapshot JPEG: cfg=%+v err=%v", cfg, err)
	}

	// 3. MJPEG stream returns continuous multipart JPEG frames.
	streamCtx, cancelStream := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelStream()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, baseURL+"/stream", nil)
	streamResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	defer streamResp.Body.Close()

	mediaType, params, err := mime.ParseMediaType(streamResp.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/x-mixed-replace" || params["boundary"] == "" {
		t.Fatalf("unexpected MJPEG Content-Type %q (err=%v)", streamResp.Header.Get("Content-Type"), err)
	}

	mr := multipart.NewReader(streamResp.Body, params["boundary"])
	for i := 0; i < 2; i++ {
		part, err := mr.NextPart()
		if err != nil {
			t.Fatalf("read MJPEG frame %d: %v", i, err)
		}
		frameBytes, err := io.ReadAll(part)
		part.Close()
		if err != nil {
			t.Fatalf("read MJPEG frame %d body: %v", i, err)
		}
		fCfg, err := jpeg.DecodeConfig(bytes.NewReader(frameBytes))
		if err != nil || fCfg.Width != 320 || fCfg.Height != 180 {
			t.Fatalf("invalid MJPEG frame %d JPEG: cfg=%+v err=%v", i, fCfg, err)
		}
	}
	cancelStream()

	// 4. Healthz endpoint returns JSON status.
	hResp, err := http.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	var health map[string]any
	if err := json.NewDecoder(hResp.Body).Decode(&health); err != nil {
		hResp.Body.Close()
		t.Fatalf("decode /healthz: %v", err)
	}
	hResp.Body.Close()
	if health["status"] != "ok" || health["stream_path"] != "/stream" {
		t.Fatalf("unexpected /healthz payload: %+v", health)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}
}
