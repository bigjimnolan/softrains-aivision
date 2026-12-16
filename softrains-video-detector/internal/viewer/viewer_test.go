package viewer

import (
	"image"
	"image/color"
	"testing"
	"time"

	aiclient "softrains-detector-ai-client"
	"softrains-video-detector/internal/config"
	"softrains-video-detector/internal/discovery"
)

func TestComputeGrid(t *testing.T) {
	cases := []struct {
		n        int
		wantCols int
		wantRows int
	}{
		{0, 1, 1},
		{1, 1, 1},
		{2, 2, 1},
		{3, 2, 2},
		{4, 2, 2},
		{5, 3, 2},
		{6, 3, 2},
		{7, 3, 3},
		{9, 3, 3},
	}
	for _, tc := range cases {
		c, r := ComputeGrid(tc.n)
		if c != tc.wantCols || r != tc.wantRows {
			t.Errorf("ComputeGrid(%d) = (%d,%d), want (%d,%d)", tc.n, c, r, tc.wantCols, tc.wantRows)
		}
	}
}

func TestViewerSplitScreenLeavesNoDetectionPanesBlank(t *testing.T) {
	cams := []discovery.Camera{
		{IP: "192.168.68.55"},
		{IP: "192.168.68.62"},
		{IP: "192.168.68.95"},
		{IP: "192.168.68.114"},
	}

	v := New(config.ViewerConfig{Width: 400, Height: 200}, cams)
	cols, rows, tileW, tileH := v.GridDimensions()
	if cols != 2 || rows != 2 || tileW != 200 || tileH != 100 {
		t.Fatalf("unexpected grid: %dx%d tiles %dx%d", cols, rows, tileW, tileH)
	}

	now := time.Now()
	black := color.RGBA{R: 0, G: 0, B: 0, A: 255}

	initial := v.Compose(now)
	paneCenters := []image.Point{
		{X: 100, Y: 50},
		{X: 300, Y: 50},
		{X: 100, Y: 150},
		{X: 300, Y: 150},
	}
	for i, pt := range paneCenters {
		if got := initial.RGBAAt(pt.X, pt.Y); got != black {
			t.Fatalf("pane %d expected blank black at %v, got %+v", i, pt, got)
		}
	}

	brightGreen := color.RGBA{R: 0, G: 255, B: 0, A: 255}
	detImg := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			detImg.SetRGBA(x, y, brightGreen)
		}
	}
	v.UpdateDetection("192.168.68.55", detImg, now)
	v.UpdateDetection("192.168.68.114", detImg, now)

	composed := v.Compose(now)
	if got := composed.RGBAAt(100, 50); got != brightGreen {
		t.Errorf("pane 0 (.55) expected green detection pixel, got %+v", got)
	}
	if got := composed.RGBAAt(300, 50); got != black {
		t.Errorf("pane 1 (.62) expected blank black, got %+v", got)
	}
	if got := composed.RGBAAt(100, 150); got != black {
		t.Errorf("pane 2 (.95) expected blank black, got %+v", got)
	}
	if got := composed.RGBAAt(300, 150); got != brightGreen {
		t.Errorf("pane 3 (.114) expected green detection pixel, got %+v", got)
	}
}

func TestViewerClearAfterTTL(t *testing.T) {
	cams := []discovery.Camera{{IP: "192.168.68.55"}}
	v := New(config.ViewerConfig{Width: 100, Height: 100, ClearAfterSec: 5}, cams)

	t0 := time.Now()
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 255}
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			img.SetRGBA(x, y, blue)
		}
	}
	v.UpdateDetection("192.168.68.55", img, t0)

	if got := v.Compose(t0.Add(2*time.Second)).RGBAAt(50, 50); got != blue {
		t.Fatalf("expected tile visible before TTL, got %+v", got)
	}
	black := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	if got := v.Compose(t0.Add(6*time.Second)).RGBAAt(50, 50); got != black {
		t.Fatalf("expected tile cleared to black after TTL, got %+v", got)
	}
}

func TestFitImageToTileAreaAveragesDetail(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			if (x+y)%2 == 0 {
				src.SetRGBA(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
			} else {
				src.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}

	tile, dstRect := fitImageToTileArea(src, 100, 100)
	if dstRect != image.Rect(0, 0, 100, 100) {
		t.Fatalf("unexpected dstRect %v", dstRect)
	}
	px := tile.RGBAAt(50, 50)
	if px.R < 120 || px.R > 135 || px.G < 120 || px.G > 135 || px.B < 120 || px.B > 135 {
		t.Fatalf("expected area-averaged mid-gray (~128), got %+v", px)
	}
}

func TestViewerUpdateDetectionFrameDrawsNativeOverlays(t *testing.T) {
	cams := []discovery.Camera{{IP: "192.168.68.114"}}
	v := New(config.ViewerConfig{Width: 640, Height: 360}, cams)

	src := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 60, G: 60, B: 60, A: 255})
		}
	}

	det := aiclient.Detection{
		ClassID:     0,
		Confidence:  0.91,
		BoundingBox: image.Rect(300, 270, 900, 810),
		Pose: aiclient.Pose{
			"nose": {X: 0.5, Y: 0.5, Confidence: 0.85},
		},
	}

	now := time.Now()
	v.UpdateDetectionFrame("192.168.68.114", src, []aiclient.Detection{det}, "Cam: 192.168.68.114 | Dets: 1", now)

	composed := v.Compose(now)
	if got := composed.RGBAAt(100, 90); got != overlayBoxColor {
		t.Errorf("expected crisp native green box pixel at (100,90), got %+v", got)
	}
	if got := composed.RGBAAt(200, 180); got != overlayPoseColor {
		t.Errorf("expected crisp native cyan pose pixel at (200,180), got %+v", got)
	}
}

func TestViewerBlankTileStatusLabels(t *testing.T) {
	cams := []discovery.Camera{
		{IP: "192.168.68.55", Model: "IP5M-T1179EB"},
		{IP: "192.168.68.62", Name: "Garage"},
		{IP: "192.168.68.78", Name: "Living Room"},
	}
	v := New(config.ViewerConfig{Width: 800, Height: 400}, cams)
	now := time.Now()

	v.UpdateCameraStatus("192.168.68.62", 5, "", now)
	v.UpdateCameraStatus("192.168.68.78", 0, "capture timeout", now)

	composed := v.Compose(now)

	hasColorInRect := func(r image.Rectangle, want color.RGBA) bool {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if composed.RGBAAt(x, y) == want {
					return true
				}
			}
		}
		return false
	}

	if !hasColorInRect(image.Rect(0, 0, 400, 40), labelWaitingColor) {
		t.Errorf("expected waiting label color in pane 0 top-left")
	}
	if !hasColorInRect(image.Rect(400, 0, 800, 40), labelOnlineColor) {
		t.Errorf("expected online label color in pane 1 top-left")
	}
	if !hasColorInRect(image.Rect(0, 200, 400, 240), labelOfflineColor) {
		t.Errorf("expected offline label color in pane 2 top-left")
	}
}

func TestViewerLiveUpdatesAndDetectionHoldTimer(t *testing.T) {
	if got := (config.ViewerConfig{}).EffectiveDetectionHold(); got != 60*time.Minute {
		t.Fatalf("default EffectiveDetectionHold() = %v, want 60m", got)
	}

	cams := []discovery.Camera{
		{IP: "192.168.68.55", Name: "Driveway"},
		{IP: "192.168.68.62", Name: "Garage"},
	}
	v := New(config.ViewerConfig{
		Width:                400,
		Height:               100,
		DetectionHoldMinutes: 60,
	}, cams)

	solidImg := func(c color.RGBA) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 200, 100))
		for y := 0; y < 100; y++ {
			for x := 0; x < 200; x++ {
				img.SetRGBA(x, y, c)
			}
		}
		return img
	}

	t0 := time.Now()
	live1 := color.RGBA{R: 30, G: 60, B: 90, A: 255}
	live2 := color.RGBA{R: 90, G: 60, B: 30, A: 255}
	detColor := color.RGBA{R: 0, G: 255, B: 0, A: 255}

	v.UpdateLiveFrame("192.168.68.55", solidImg(live1), 1, t0)
	v.UpdateLiveFrame("192.168.68.62", solidImg(live1), 1, t0)
	c0 := v.Compose(t0)
	if got := c0.RGBAAt(100, 70); got != live1 {
		t.Fatalf("pane 0 expected live1 %+v, got %+v", live1, got)
	}
	if got := c0.RGBAAt(300, 70); got != live1 {
		t.Fatalf("pane 1 expected live1 %+v, got %+v", live1, got)
	}

	tDet := t0.Add(1 * time.Minute)
	v.UpdateDetection("192.168.68.55", solidImg(detColor), tDet)

	tMid := tDet.Add(30 * time.Minute)
	v.UpdateLiveFrame("192.168.68.55", solidImg(live2), 1800, tMid)
	v.UpdateLiveFrame("192.168.68.62", solidImg(live2), 1800, tMid)
	cMid := v.Compose(tMid)
	if got := cMid.RGBAAt(100, 70); got != detColor {
		t.Fatalf("pane 0 should keep pinned detection during 60m hold, got %+v", got)
	}
	if got := cMid.RGBAAt(300, 70); got != live2 {
		t.Fatalf("pane 1 should continuously update to live2, got %+v", got)
	}

	tAfter := tDet.Add(61 * time.Minute)
	v.UpdateLiveFrame("192.168.68.55", solidImg(live2), 3660, tAfter)
	cAfter := v.Compose(tAfter)
	if got := cAfter.RGBAAt(100, 70); got != live2 {
		t.Fatalf("pane 0 should resume live2 after 60m hold expires, got %+v", got)
	}
}

func TestViewerUpdateCamerasMigratesDetectionByMAC(t *testing.T) {
	v := New(config.ViewerConfig{Width: 400, Height: 200, DetectionHoldMinutes: 60}, []discovery.Camera{
		{IP: "192.168.68.80", MAC: "9c:8e:cd:37:90:e4", Name: "Living Room"},
	})

	now := time.Now()
	detColor := color.RGBA{R: 0, G: 255, B: 0, A: 255}
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			img.SetRGBA(x, y, detColor)
		}
	}
	v.UpdateDetection("192.168.68.80", img, now)

	// Rediscovery sees the same camera moved from .80 -> .78 (same MAC) plus a second camera at .55.
	v.UpdateCameras([]discovery.Camera{
		{IP: "192.168.68.78", MAC: "9c:8e:cd:37:90:e4", Name: "Living Room"},
		{IP: "192.168.68.55", MAC: "a0:60:32:05:e0:b8", Name: "Driveway"},
	})

	cols, rows, _, _ := v.GridDimensions()
	if cols != 2 || rows != 1 {
		t.Fatalf("expected grid resized to 2x1, got %dx%d", cols, rows)
	}
	composed := v.Compose(now.Add(1 * time.Minute))
	if got := composed.RGBAAt(100, 100); got != detColor {
		t.Fatalf("expected pinned detection migrated to new IP .78 in pane 0, got %+v", got)
	}
}
