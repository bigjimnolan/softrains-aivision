package viewer

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	aiclient "softrains-detector-ai-client"
)

func TestRenderDetectionOverlayDrawsBoxAndPose(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 50, G: 50, B: 50, A: 255})
		}
	}

	det := aiclient.Detection{
		ClassID:     0,
		Confidence:  0.88,
		BoundingBox: image.Rect(100, 100, 300, 400),
		Center:      image.Pt(200, 250),
		Pose: aiclient.Pose{
			"left_wrist":  {X: 0.5, Y: 0.5, Confidence: 0.9},
			"right_ankle": {X: 0.2, Y: 0.9, Confidence: 0.15},
		},
	}

	out := RenderDetectionOverlay(src, []aiclient.Detection{det}, "Cam: 192.168.68.114 | Dets: 1")

	if boxPx := out.RGBAAt(100, 100); boxPx != overlayBoxColor {
		t.Errorf("expected green box border at (100,100), got %+v", boxPx)
	}
	if kpPx := out.RGBAAt(200, 250); kpPx != overlayPoseColor {
		t.Errorf("expected cyan pose keypoint at (200,250), got %+v", kpPx)
	}
	if skippedPx := out.RGBAAt(140, 370); skippedPx == overlayPoseColor {
		t.Errorf("expected low-confidence keypoint at (140,370) not to be drawn")
	}

	encoded, err := EncodeAnnotatedJPEG(src, []aiclient.Detection{det}, "Cam: 192.168.68.114 | Dets: 1", 90)
	if err != nil {
		t.Fatalf("EncodeAnnotatedJPEG: %v", err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("decode annotated jpeg config: %v", err)
	}
	if cfg.Width != 640 || cfg.Height != 480 {
		t.Errorf("got dimensions %dx%d, want 640x480", cfg.Width, cfg.Height)
	}
}
