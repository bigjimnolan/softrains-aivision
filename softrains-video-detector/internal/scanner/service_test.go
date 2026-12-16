package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	aiclient "softrains-detector-ai-client"
	"softrains-video-detector/internal/config"
	"softrains-video-detector/internal/discovery"
	"softrains-video-detector/internal/mqttclient"
	"softrains-video-detector/internal/viewer"
)

func encodeSolidJPEG(t *testing.T, w, h int, bg color.RGBA, box *image.Rectangle, boxColor color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg
			if box != nil && image.Pt(x, y).In(*box) {
				c = boxColor
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

type mockProcessor struct {
	calls atomic.Int32
	dets  []aiclient.Detection
}

func (m *mockProcessor) DetectImage(_ context.Context, _ image.Image, _ string) ([]aiclient.Detection, *aiclient.DetectResponse, error) {
	m.calls.Add(1)
	return m.dets, &aiclient.DetectResponse{Count: len(m.dets)}, nil
}

type mockPublisher struct {
	mu       sync.Mutex
	topics   []string
	payloads [][]byte
}

func (m *mockPublisher) Publish(_ context.Context, topic string, payload []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.topics = append(m.topics, topic)
	cp := make([]byte, len(payload))
	copy(cp, payload)
	m.payloads = append(m.payloads, cp)
	return nil
}

func TestMotionComparison(t *testing.T) {
	bg := color.RGBA{R: 40, G: 40, B: 40, A: 255}
	imgA, _, _ := image.Decode(bytes.NewReader(encodeSolidJPEG(t, 160, 90, bg, nil, bg)))
	imgSame, _, _ := image.Decode(bytes.NewReader(encodeSolidJPEG(t, 160, 90, bg, nil, bg)))

	box := image.Rect(40, 20, 120, 70)
	imgMoved, _, _ := image.Decode(bytes.NewReader(encodeSolidJPEG(t, 160, 90, bg, &box, color.RGBA{R: 230, G: 230, B: 230, A: 255})))

	thumbA := BuildGrayscaleThumbnail(imgA, 64, 36)
	thumbSame := BuildGrayscaleThumbnail(imgSame, 64, 36)
	thumbMoved := BuildGrayscaleThumbnail(imgMoved, 64, 36)

	if noChange := CompareThumbnails(thumbA, thumbSame, 20, 1.5); noChange.Changed {
		t.Fatalf("expected no motion for identical frames, got %+v", noChange)
	}
	moved := CompareThumbnails(thumbA, thumbMoved, 20, 1.5)
	if !moved.Changed || moved.ChangedPercent < 10.0 {
		t.Fatalf("expected motion for changed frame, got %+v", moved)
	}
}

func TestServiceTracksPreviousLatestAndGatesAI(t *testing.T) {
	bg := color.RGBA{R: 30, G: 30, B: 30, A: 255}
	frame1 := encodeSolidJPEG(t, 160, 90, bg, nil, bg)
	frame2 := encodeSolidJPEG(t, 160, 90, bg, nil, bg)
	box := image.Rect(30, 15, 130, 75)
	frame3 := encodeSolidJPEG(t, 160, 90, bg, &box, color.RGBA{R: 240, G: 240, B: 240, A: 255})

	frames := [][]byte{frame1, frame2, frame3}
	idx := 0

	saveDir := t.TempDir()
	cfg := config.Config{
		PollIntervalMs:    1000,
		SaveDetectionsDir: saveDir,
	}
	cfg.ApplyDefaults()

	proc := &mockProcessor{
		dets: []aiclient.Detection{
			{ClassID: 0, Confidence: 0.91, BoundingBox: image.Rect(30, 15, 130, 75), Center: image.Pt(80, 45)},
		},
	}

	cam := discovery.Camera{
		IP:          "192.168.68.114",
		MAC:         "f0:00:05:1e:a3:43",
		Model:       "PG2386IRCS-P",
		Active:      true,
		CaptureMode: "direct_http",
	}

	var events []Event
	svc := NewService(cfg, []discovery.Camera{cam}, nil, proc, func(ev Event) {
		events = append(events, ev)
	})
	svc.SetCaptureFunc(func(_ context.Context, _ discovery.Camera) ([]byte, string, error) {
		b := frames[idx]
		idx++
		return b, "direct_http", nil
	})

	ev1 := svc.PollOnce(context.Background(), cam)
	if !ev1.FirstFrame || !ev1.AICalled || ev1.DetectionCount != 1 {
		t.Fatalf("unexpected poll 1 event: %+v", ev1)
	}
	st1, ok := svc.CameraStateSnapshot(cam.IP)
	if !ok || st1.Previous != nil || st1.Latest == nil {
		t.Fatalf("expected Previous=nil Latest!=nil after poll 1, got %+v", st1)
	}

	ev2 := svc.PollOnce(context.Background(), cam)
	if ev2.AICalled || ev2.Motion == nil || ev2.Motion.Changed {
		t.Fatalf("expected unchanged frame not to call AI, got %+v", ev2)
	}
	st2, _ := svc.CameraStateSnapshot(cam.IP)
	if st2.Previous == nil || st2.Latest == nil || st2.Previous == st2.Latest {
		t.Fatalf("expected distinct Previous and Latest after poll 2")
	}

	ev3 := svc.PollOnce(context.Background(), cam)
	if !ev3.AICalled || ev3.Motion == nil || !ev3.Motion.Changed || ev3.DetectionCount != 1 {
		t.Fatalf("unexpected poll 3 event: %+v", ev3)
	}
	if ev3.SavedPath == "" {
		t.Fatal("expected detection image to be saved")
	}
	if _, err := os.Stat(ev3.SavedPath); err != nil {
		t.Fatalf("expected saved detection image on disk: %v", err)
	}
	if proc.calls.Load() != 2 || len(events) != 3 {
		t.Errorf("got calls=%d events=%d, want 2 and 3", proc.calls.Load(), len(events))
	}
}

func TestRequireValidPoseAndMQTTDetectionPayload(t *testing.T) {
	bg := color.RGBA{R: 30, G: 30, B: 30, A: 255}
	frame := encodeSolidJPEG(t, 160, 90, bg, nil, bg)

	lowPoseDet := aiclient.Detection{
		ClassID:     0,
		Confidence:  0.88,
		BoundingBox: image.Rect(10, 10, 50, 80),
		Pose:        aiclient.Pose{"nose": {X: 0.5, Y: 0.2, Confidence: 0.45}},
	}
	validPoseDet := aiclient.Detection{
		ClassID:     0,
		Confidence:  0.85,
		BoundingBox: image.Rect(10, 12, 60, 80),
		Pose:        aiclient.Pose{"nose": {X: 0.5, Y: 0.2, Confidence: 0.75}},
	}

	cam := discovery.Camera{
		IP:          "192.168.68.114",
		MAC:         "f0:00:05:1e:a3:43",
		Name:        "FrontYard",
		Active:      true,
		CaptureMode: "direct_http",
	}

	cfg := config.Config{
		RequireValidPose:  true,
		MinPoseConfidence: 0.5,
		MinPoseKeypoints:  1,
		SaveDetectionsDir: t.TempDir(),
		MQTT: config.MQTTConfig{
			Enabled: true,
			Broker:  "https://cam2hub.local:1884",
			Topic:   "softrains/detections",
			QoS:     1,
		},
	}
	cfg.ApplyDefaults()

	pub := &mockPublisher{}
	svc := NewService(cfg, []discovery.Camera{cam}, nil, &mockProcessor{dets: []aiclient.Detection{lowPoseDet, validPoseDet}}, nil)
	svc.SetPublisher(pub)
	svc.SetCaptureFunc(func(_ context.Context, _ discovery.Camera) ([]byte, string, error) {
		return frame, "direct_http", nil
	})

	ev := svc.PollOnce(context.Background(), cam)
	if ev.DetectionCount != 1 || !ev.MQTTPublished || ev.MQTTTopic != "softrains/detections" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if len(pub.payloads) != 1 {
		t.Fatalf("expected 1 MQTT payload, got %d", len(pub.payloads))
	}

	var decoded mqttclient.DetectionPayload
	if err := json.Unmarshal(pub.payloads[0], &decoded); err != nil {
		t.Fatalf("unmarshal DetectionPayload: %v", err)
	}
	if decoded.Camera != "FrontYard" || decoded.Label != "person" || len(decoded.Box) != 4 || decoded.Box[0] != 10 || decoded.Box[1] != 12 || decoded.Box[2] != 60 || decoded.Box[3] != 80 {
		t.Errorf("unexpected DetectionPayload: %+v", decoded)
	}
	if len(decoded.FrameSize) != 2 || decoded.FrameSize[0] != 160 || decoded.FrameSize[1] != 90 {
		t.Errorf("unexpected FrameSize: %v", decoded.FrameSize)
	}
}

func TestServiceReconcileCamerasDynamicLifecycle(t *testing.T) {
	bg := color.RGBA{R: 30, G: 30, B: 30, A: 255}
	frame := encodeSolidJPEG(t, 160, 90, bg, nil, bg)

	cfg := config.Config{
		PollIntervalMs: 50,
	}
	cfg.ApplyDefaults()

	cam1 := discovery.Camera{IP: "192.168.68.55", MAC: "a0:60:32:05:e0:b8", Active: true, CaptureMode: "direct_http"}
	cam2 := discovery.Camera{IP: "192.168.68.62", MAC: "a0:60:32:03:02:98", Active: true, CaptureMode: "direct_http"}
	cam3 := discovery.Camera{IP: "192.168.68.78", MAC: "9c:8e:cd:37:90:e4", Active: true, CaptureMode: "direct_http"}

	var (
		mu       sync.Mutex
		polledIP = make(map[string]int)
	)

	svc := NewService(cfg, []discovery.Camera{cam1}, nil, nil, nil)
	v := viewer.New(cfg.Viewer, svc.ActiveCameras())
	svc.SetViewer(v)
	svc.SetCaptureFunc(func(_ context.Context, c discovery.Camera) ([]byte, string, error) {
		mu.Lock()
		polledIP[c.IP]++
		mu.Unlock()
		return frame, "direct_http", nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- svc.Run(ctx)
	}()

	time.Sleep(120 * time.Millisecond)

	// Reconcile: remove cam1, add cam2 and cam3.
	added, removed := svc.ReconcileCameras([]discovery.Camera{cam2, cam3})
	if len(added) != 2 || added[0] != cam2.IP || added[1] != cam3.IP {
		t.Fatalf("unexpected added: %v", added)
	}
	if len(removed) != 1 || removed[0] != cam1.IP {
		t.Fatalf("unexpected removed: %v", removed)
	}

	cols, rows, _, _ := v.GridDimensions()
	if cols != 2 || rows != 1 {
		t.Fatalf("expected viewer grid updated to 2x1, got %dx%d", cols, rows)
	}

	time.Sleep(120 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Service.Run returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if polledIP[cam1.IP] == 0 || polledIP[cam2.IP] == 0 || polledIP[cam3.IP] == 0 {
		t.Fatalf("expected all cameras to be polled during their active lifetime: %v", polledIP)
	}
}
