package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	aiclient "softrains-detector-ai-client"
	"softrains-video-detector/internal/config"
	"softrains-video-detector/internal/discovery"
	"softrains-video-detector/internal/mqttclient"
	"softrains-video-detector/internal/viewer"
)

// Processor abstracts the shared softrains-detector-ai-client for AI image inference.
type Processor interface {
	DetectImage(ctx context.Context, frame image.Image, requestID string) ([]aiclient.Detection, *aiclient.DetectResponse, error)
}

// Publisher abstracts publishing serialized detection events (satisfied by *mqttclient.Client).
type Publisher interface {
	Publish(ctx context.Context, topic string, payload []byte) error
}

// CaptureFunc retrieves a single JPEG frame from a camera.
type CaptureFunc func(ctx context.Context, cam discovery.Camera) (jpegBytes []byte, captureMode string, err error)

// DiscoverFunc scans the LAN and returns an updated discovery.ScanResult for background rediscovery.
type DiscoverFunc func(ctx context.Context) (*discovery.ScanResult, error)

// RediscoveryCallback is invoked after each periodic rediscovery cycle.
type RediscoveryCallback func(added, removed []string, activeTotal int, err error)

// Frame holds a captured camera image along with its grayscale thumbnail for motion comparison.
type Frame struct {
	JPEG        []byte
	Image       image.Image
	Thumb       []uint8
	CaptureMode string
	CapturedAt  time.Time
}

// CameraState tracks the previous and latest captured frames for a single camera.
type CameraState struct {
	Camera       discovery.Camera
	Previous     *Frame
	Latest       *Frame
	FrameCount   uint64
	LastMotionAt time.Time
	LastError    string
}

// Event describes the outcome of a poll cycle for a camera.
type Event struct {
	Timestamp      string               `json:"timestamp"`
	RequestID      string               `json:"request_id,omitempty"`
	CameraIP       string               `json:"camera_ip"`
	CameraMAC      string               `json:"camera_mac,omitempty"`
	CameraName     string               `json:"camera_name,omitempty"`
	CameraModel    string               `json:"camera_model,omitempty"`
	CaptureMode    string               `json:"capture_mode,omitempty"`
	FrameNumber    uint64               `json:"frame_number"`
	FirstFrame     bool                 `json:"first_frame,omitempty"`
	Motion         *MotionResult        `json:"motion,omitempty"`
	AICalled       bool                 `json:"ai_called"`
	AILatencyMs    int64                `json:"ai_latency_ms,omitempty"`
	DetectionCount int                  `json:"detection_count"`
	Detections     []aiclient.Detection `json:"detections,omitempty"`
	SavedPath      string               `json:"saved_path,omitempty"`
	MQTTPublished  bool                 `json:"mqtt_published,omitempty"`
	MQTTTopic      string               `json:"mqtt_topic,omitempty"`
	Error          string               `json:"error,omitempty"`
}

type cameraWorker struct {
	cam    discovery.Camera
	cancel context.CancelFunc
}

// Service polls active cameras at a configured interval, maintains previous + latest frames per camera,
// performs local motion comparison, forwards changed frames to the AI image processor, publishes
// detections over TLS MQTT, updates the split-screen viewer, and optionally runs periodic rediscovery.
type Service struct {
	cfg           config.Config
	creds         *discovery.CredentialStore
	processor     Processor
	publisher     Publisher
	captureFn     CaptureFunc
	discoverFn    DiscoverFunc
	onEvent       func(Event)
	onRediscovery RediscoveryCallback
	viewer        *viewer.Viewer
	httpClient    *http.Client
	reqCounter    atomic.Uint64

	mu       sync.RWMutex
	cameras  []discovery.Camera
	states   map[string]*CameraState
	workers  map[string]*cameraWorker
	runCtx   context.Context
	workerWG sync.WaitGroup
}

// NewService constructs an image scanning Service for the provided initial cameras.
func NewService(
	cfg config.Config,
	cameras []discovery.Camera,
	creds *discovery.CredentialStore,
	processor Processor,
	onEvent func(Event),
) *Service {
	cfg.ApplyDefaults()

	httpTimeout := cfg.CaptureTimeout()
	if httpTimeout > 3*time.Second {
		httpTimeout = 3 * time.Second
	}
	httpClient := discovery.NewCaptureHTTPClient(httpTimeout)

	active := filterPollableCameras(cameras)
	states := make(map[string]*CameraState, len(active))
	for _, cam := range active {
		states[cam.IP] = &CameraState{Camera: cam}
	}

	svc := &Service{
		cfg:        cfg,
		creds:      creds,
		processor:  processor,
		onEvent:    onEvent,
		httpClient: httpClient,
		cameras:    active,
		states:     states,
		workers:    make(map[string]*cameraWorker, len(active)),
	}

	svc.captureFn = func(ctx context.Context, cam discovery.Camera) ([]byte, string, error) {
		return discovery.CaptureCameraJPEG(ctx, httpClient, cam, creds, cfg.CaptureTimeout(), cfg.FFmpegPath)
	}

	svc.discoverFn = func(ctx context.Context) (*discovery.ScanResult, error) {
		cidr := cfg.DiscoveryCIDR
		if cidr == "" {
			cidr = "192.168.68.0/24"
		}
		return discovery.Scan(ctx, discovery.Options{
			CIDR:             cidr,
			Timeout:          1 * time.Second,
			MulticastTimeout: 2 * time.Second,
			CaptureTimeout:   cfg.CaptureTimeout(),
			Concurrency:      128,
			EnableMulticast:  true,
			ProbeCapture:     true,
			ProbeStreams:     true,
			Credentials:      creds,
			FFmpegPath:       cfg.FFmpegPath,
		})
	}

	return svc
}

// SetCaptureFunc overrides the frame capture implementation (primarily for tests).
func (s *Service) SetCaptureFunc(fn CaptureFunc) { s.captureFn = fn }

// SetDiscoverFunc overrides the background rediscovery function (primarily for tests).
func (s *Service) SetDiscoverFunc(fn DiscoverFunc) { s.discoverFn = fn }

// SetRediscoveryCallback registers a listener called after each periodic rediscovery pass.
func (s *Service) SetRediscoveryCallback(cb RediscoveryCallback) { s.onRediscovery = cb }

// SetViewer attaches a split-screen Viewer to receive live frames and annotated detections per camera.
func (s *Service) SetViewer(v *viewer.Viewer) { s.viewer = v }

// SetPublisher attaches an MQTT (or compatible) Publisher to publish verified detection events.
func (s *Service) SetPublisher(p Publisher) { s.publisher = p }

// ActiveCameras returns a snapshot of the cameras currently being polled.
func (s *Service) ActiveCameras() []discovery.Camera {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]discovery.Camera, len(s.cameras))
	copy(out, s.cameras)
	return out
}

// CameraStateSnapshot returns a shallow copy of the current Previous/Latest state for ip.
func (s *Service) CameraStateSnapshot(ip string) (CameraState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.states[ip]
	if !ok {
		return CameraState{}, false
	}
	return *st, true
}

// Run starts one polling worker per active camera (and optional periodic rediscovery) and blocks until ctx is cancelled.
func (s *Service) Run(ctx context.Context) error {
	rediscoveryInterval := s.cfg.RediscoveryInterval()

	s.mu.Lock()
	initialCams := make([]discovery.Camera, len(s.cameras))
	copy(initialCams, s.cameras)
	if len(initialCams) == 0 && rediscoveryInterval <= 0 {
		s.mu.Unlock()
		return fmt.Errorf("no active cameras available to poll")
	}
	s.runCtx = ctx
	s.mu.Unlock()

	if s.cfg.SaveDetectionsDir != "" {
		if err := os.MkdirAll(s.cfg.SaveDetectionsDir, 0o755); err != nil {
			return fmt.Errorf("create save_detections_dir %q: %w", s.cfg.SaveDetectionsDir, err)
		}
	}

	s.ReconcileCameras(initialCams)

	if rediscoveryInterval > 0 {
		s.workerWG.Add(1)
		go func() {
			defer s.workerWG.Done()
			s.rediscoveryLoop(ctx, rediscoveryInterval)
		}()
	}

	<-ctx.Done()
	s.stopAllWorkers()
	s.workerWG.Wait()
	return nil
}

// ReconcileCameras dynamically adds workers for newly discovered cameras, refreshes metadata for existing ones,
// stops workers for disappeared cameras, and updates the split-screen viewer layout.
func (s *Service) ReconcileCameras(cameras []discovery.Camera) (added, removed []string) {
	active := filterPollableCameras(cameras)
	activeByIP := make(map[string]discovery.Camera, len(active))
	for _, c := range active {
		activeByIP[c.IP] = c
	}

	s.mu.Lock()
	s.cameras = active

	// Stop workers for cameras no longer active.
	for ip, w := range s.workers {
		if _, stillActive := activeByIP[ip]; !stillActive {
			w.cancel()
			delete(s.workers, ip)
			delete(s.states, ip)
			removed = append(removed, ip)
		}
	}

	// Add or update workers for active cameras.
	for _, cam := range active {
		if w, exists := s.workers[cam.IP]; exists {
			w.cam = cam
			if st, ok := s.states[cam.IP]; ok {
				st.Camera = cam
			}
			continue
		}

		if _, ok := s.states[cam.IP]; !ok {
			s.states[cam.IP] = &CameraState{Camera: cam}
		} else {
			s.states[cam.IP].Camera = cam
		}

		if s.runCtx != nil && s.runCtx.Err() == nil {
			camCtx, cancel := context.WithCancel(s.runCtx)
			s.workers[cam.IP] = &cameraWorker{cam: cam, cancel: cancel}
			s.workerWG.Add(1)
			go func(ip string, cctx context.Context) {
				defer s.workerWG.Done()
				s.pollCameraLoop(cctx, ip)
			}(cam.IP, camCtx)
		}
		added = append(added, cam.IP)
	}
	s.mu.Unlock()

	sort.Strings(added)
	sort.Strings(removed)

	if s.viewer != nil {
		s.viewer.UpdateCameras(active)
	}
	return added, removed
}

func (s *Service) rediscoveryLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			res, err := s.discoverFn(ctx)
			if err != nil {
				if s.onRediscovery != nil {
					s.onRediscovery(nil, nil, len(s.ActiveCameras()), err)
				}
				continue
			}
			if res == nil {
				continue
			}
			added, removed := s.ReconcileCameras(res.Cameras)
			if s.cfg.CamerasFile != "" && (len(added) > 0 || len(removed) > 0) {
				_ = config.SaveScanResult(s.cfg.CamerasFile, res)
			}
			if s.onRediscovery != nil {
				s.onRediscovery(added, removed, len(s.ActiveCameras()), nil)
			}
		}
	}
}

func (s *Service) stopAllWorkers() {
	s.mu.Lock()
	for ip, w := range s.workers {
		w.cancel()
		delete(s.workers, ip)
	}
	s.mu.Unlock()
}

func (s *Service) currentCamera(ip string) (discovery.Camera, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if w, ok := s.workers[ip]; ok {
		return w.cam, true
	}
	if st, ok := s.states[ip]; ok {
		return st.Camera, true
	}
	return discovery.Camera{}, false
}

func (s *Service) pollCameraLoop(ctx context.Context, ip string) {
	if cam, ok := s.currentCamera(ip); ok {
		s.PollOnce(ctx, cam)
	}

	ticker := time.NewTicker(s.cfg.PollInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			cam, ok := s.currentCamera(ip)
			if !ok {
				return
			}
			s.PollOnce(ctx, cam)
		}
	}
}

// PollOnce executes a single capture -> frame-history update -> local motion compare -> AI processor -> MQTT/viewer cycle.
func (s *Service) PollOnce(ctx context.Context, cam discovery.Camera) Event {
	now := time.Now()
	ev := Event{
		Timestamp:   now.Format(time.RFC3339Nano),
		CameraIP:    cam.IP,
		CameraMAC:   cam.MAC,
		CameraName:  cam.Name,
		CameraModel: cam.Model,
	}

	captureCtx, cancelCapture := context.WithTimeout(ctx, s.cfg.CaptureTimeout())
	jpegBytes, mode, err := s.captureFn(captureCtx, cam)
	cancelCapture()
	if err != nil {
		ev.Error = fmt.Sprintf("capture failed: %v", err)
		s.recordError(cam.IP, ev.Error)
		if s.viewer != nil {
			s.viewer.UpdateCameraStatus(cam.IP, 0, ev.Error, now)
		}
		s.emit(ev)
		return ev
	}
	ev.CaptureMode = mode

	img, _, err := image.Decode(bytes.NewReader(jpegBytes))
	if err != nil {
		ev.Error = fmt.Sprintf("decode jpeg failed: %v", err)
		s.recordError(cam.IP, ev.Error)
		if s.viewer != nil {
			s.viewer.UpdateCameraStatus(cam.IP, 0, ev.Error, now)
		}
		s.emit(ev)
		return ev
	}

	thumb := BuildGrayscaleThumbnail(img, s.cfg.Motion.SampleWidth, s.cfg.Motion.SampleHeight)
	latest := &Frame{
		JPEG:        jpegBytes,
		Image:       img,
		Thumb:       thumb,
		CaptureMode: mode,
		CapturedAt:  now,
	}

	prev, frameNum := s.advanceFrame(cam.IP, latest)
	ev.FrameNumber = frameNum
	if s.viewer != nil {
		s.viewer.UpdateCameraStatus(cam.IP, frameNum, "", now)
	}

	shouldSend := false
	if !s.cfg.Motion.IsEnabled() {
		shouldSend = true
	} else if prev == nil {
		ev.FirstFrame = true
		shouldSend = s.cfg.Motion.ShouldSendFirstFrame()
	} else {
		motion := CompareThumbnails(
			prev.Thumb,
			latest.Thumb,
			s.cfg.Motion.PixelDiffThreshold,
			s.cfg.Motion.ChangedPercentThreshold,
		)
		ev.Motion = &motion
		shouldSend = motion.Changed
		if motion.Changed {
			s.recordMotion(cam.IP, now)
		}
	}

	if shouldSend && s.processor != nil {
		reqID := fmt.Sprintf("%s-%d", cam.IP, s.reqCounter.Add(1))
		ev.RequestID = reqID
		ev.AICalled = true

		aiStart := time.Now()
		aiCtx, cancelAI := context.WithTimeout(ctx, s.cfg.AI.EffectiveTimeout())
		dets, resp, aiErr := s.processor.DetectImage(aiCtx, latest.Image, reqID)
		cancelAI()
		ev.AILatencyMs = time.Since(aiStart).Milliseconds()

		if aiErr != nil {
			ev.Error = fmt.Sprintf("ai processor failed: %v", aiErr)
		} else {
			if s.cfg.RequireValidPose {
				dets = FilterDetectionsWithValidPose(dets, resp, s.cfg.MinPoseConfidence, s.cfg.MinPoseKeypoints)
			}
			ev.DetectionCount = len(dets)
			ev.Detections = dets
			if len(dets) > 0 && (s.viewer != nil || s.cfg.SaveDetectionsDir != "") {
				header := formatDetectionHeader(cam, len(dets), frameNum, now)
				if s.viewer != nil && latest.Image != nil {
					s.viewer.UpdateDetectionFrame(cam.IP, latest.Image, dets, header, now)
				}
				if s.cfg.SaveDetectionsDir != "" {
					annotated := viewer.RenderDetectionOverlay(latest.Image, dets, header)
					ev.SavedPath = s.saveDetectionImage(cam, latest.JPEG, annotated, now)
				}
			}
			if len(dets) > 0 && s.publisher != nil {
				topic := resolveMQTTTopic(s.cfg.MQTT.Topic, cam)
				bounds := latest.Image.Bounds()
				frameSize := []int{bounds.Dx(), bounds.Dy()}
				camName := cam.Name
				if camName == "" {
					camName = cam.IP
				}

				publishedAny := false
				for i, det := range dets {
					msg := mqttclient.DetectionPayload{
						ID:         fmt.Sprintf("%s-%d", reqID, i),
						Camera:     camName,
						Label:      "person",
						Confidence: float64(det.Confidence),
						Box: []int{
							det.BoundingBox.Min.X,
							det.BoundingBox.Min.Y,
							det.BoundingBox.Max.X,
							det.BoundingBox.Max.Y,
						},
						FrameSize: frameSize,
						Timestamp: now.UTC().Format(time.RFC3339),
					}
					payload, mErr := json.Marshal(msg)
					if mErr != nil {
						ev.Error = fmt.Sprintf("marshal mqtt payload failed: %v", mErr)
						break
					}
					pubCtx, cancelPub := context.WithTimeout(ctx, s.cfg.MQTTClientConfig().EffectiveTimeout())
					pubErr := s.publisher.Publish(pubCtx, topic, payload)
					cancelPub()
					if pubErr != nil {
						ev.Error = fmt.Sprintf("mqtt publish failed: %v", pubErr)
						break
					}
					publishedAny = true
				}
				if publishedAny {
					ev.MQTTPublished = true
					ev.MQTTTopic = topic
				}
			}
		}
	}

	if s.viewer != nil && ev.DetectionCount == 0 && latest.Image != nil {
		s.viewer.UpdateLiveFrame(cam.IP, latest.Image, frameNum, now)
	}

	s.emit(ev)
	return ev
}

func (s *Service) advanceFrame(ip string, latest *Frame) (prev *Frame, frameNum uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[ip]
	if !ok {
		st = &CameraState{Camera: discovery.Camera{IP: ip}}
		s.states[ip] = st
	}
	prev = st.Latest
	st.Previous = prev
	st.Latest = latest
	st.FrameCount++
	st.LastError = ""
	return prev, st.FrameCount
}

func (s *Service) recordMotion(ip string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.states[ip]; ok {
		st.LastMotionAt = at
	}
}

func (s *Service) recordError(ip, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.states[ip]; ok {
		st.LastError = errMsg
	}
}

func formatDetectionHeader(cam discovery.Camera, detCount int, frameNum uint64, at time.Time) string {
	camLabel := cam.IP
	if cam.Name != "" {
		camLabel = fmt.Sprintf("%s (%s)", cam.IP, cam.Name)
	} else if cam.Model != "" {
		camLabel = fmt.Sprintf("%s (%s)", cam.IP, cam.Model)
	}
	return fmt.Sprintf("Cam: %s | Dets: %d | Frame: %d | %s", camLabel, detCount, frameNum, at.Format("15:04:05"))
}

func (s *Service) saveDetectionImage(cam discovery.Camera, rawJPEG []byte, annotated *image.RGBA, at time.Time) string {
	base := discovery.FormatSnapshotFilename(cam.IP, cam.MAC)
	stem := base[:len(base)-len(".jpg")]
	name := fmt.Sprintf("%s_%s.jpg", stem, at.Format("20060102T150405"))
	fullPath := filepath.Join(s.cfg.SaveDetectionsDir, name)

	data := rawJPEG
	if annotated != nil {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, annotated, &jpeg.Options{Quality: 90}); err == nil && buf.Len() > 0 {
			data = buf.Bytes()
		}
	}
	if err := os.WriteFile(fullPath, data, 0o644); err != nil {
		return ""
	}
	return fullPath
}

func (s *Service) emit(ev Event) {
	if s.onEvent != nil {
		s.onEvent(ev)
	}
}

// HasValidPose returns true when a detection includes at least minKeypoints pose keypoints
// meeting or exceeding minConfidence.
func HasValidPose(det aiclient.Detection, minConfidence float32, minKeypoints int) bool {
	if len(det.Pose) == 0 {
		return false
	}
	if minKeypoints <= 0 {
		minKeypoints = 1
	}
	valid := 0
	for _, kp := range det.Pose {
		if kp.Confidence >= minConfidence {
			valid++
			if valid >= minKeypoints {
				return true
			}
		}
	}
	return false
}

// FilterDetectionsWithValidPose keeps only detections that also returned a valid pose response.
func FilterDetectionsWithValidPose(dets []aiclient.Detection, resp *aiclient.DetectResponse, minConfidence float32, minKeypoints int) []aiclient.Detection {
	if len(dets) == 0 {
		return nil
	}
	if resp != nil && resp.PoseRequested && !resp.PoseEnabled {
		return nil
	}
	out := make([]aiclient.Detection, 0, len(dets))
	for _, d := range dets {
		if HasValidPose(d, minConfidence, minKeypoints) {
			out = append(out, d)
		}
	}
	return out
}

func resolveMQTTTopic(template string, cam discovery.Camera) string {
	if template == "" {
		template = config.DefaultMQTTTopic
	}
	replacer := strings.NewReplacer(
		"{camera_ip}", cam.IP,
		"{camera_mac}", cam.MAC,
		"{camera_name}", cam.Name,
	)
	return replacer.Replace(template)
}

func filterPollableCameras(cameras []discovery.Camera) []discovery.Camera {
	var out []discovery.Camera
	seen := make(map[string]struct{}, len(cameras))
	for _, cam := range cameras {
		if !isPollableCamera(cam) {
			continue
		}
		if _, dup := seen[cam.IP]; dup {
			continue
		}
		seen[cam.IP] = struct{}{}
		out = append(out, cam)
	}
	return out
}

func isPollableCamera(cam discovery.Camera) bool {
	if cam.IP == "" {
		return false
	}
	if cam.Active {
		return true
	}
	if cam.CaptureMode == "direct_http" || cam.CaptureMode == "rtsp" {
		return true
	}
	if cam.Capture != nil && cam.Capture.URL != "" {
		return true
	}
	return false
}
