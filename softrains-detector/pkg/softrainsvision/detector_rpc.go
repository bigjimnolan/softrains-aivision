package softrainsvision

import (
	"context"
	"fmt"
	"image"
	"softrains-detector/pkg/startup"
	"time"

	aiclient "softrains-detector-ai-client"

	"github.com/sirupsen/logrus"
	"golang.org/x/image/draw"
)

type RPCDetector struct {
	address        string
	serverName     string
	colorAnalysis  startup.ColorAnalysisConfig
	requestTimeout time.Duration
	logger         *logrus.Logger
	cameraType     startup.CameraType
	trackPose      bool
	aiClient       *aiclient.Client
}

func DetectionViewport(frameWidth, frameHeight int, cameraType startup.CameraType) image.Rectangle {
	// For fisheye cameras, we can only trust the central circular region where distortion is minimal.
	if cameraType == startup.CameraTypeFisheyeStereoLeft {
		radius := int(float64(frameWidth) * 0.45)
		centerX := frameWidth / 2
		centerY := frameHeight / 2
		return image.Rect(centerX-radius, centerY-radius, centerX+radius, centerY+radius)
	}
	// For stereo camers, we can restrict to the left half of the frame to avoid duplicate detections of the same person.
	if cameraType == startup.CameraTypeStereo {
		return image.Rect(0, 0, frameWidth/2, frameHeight)
	}
	// For normal cameras, use the full frame.
	return image.Rect(0, 0, frameWidth, frameHeight)
}

func NewHumanDetectorRPC(
	aiConfig startup.AIConfig,
	logger *logrus.Logger,
) (*RPCDetector, error) {
	requestTimeout := 10 * time.Second

	client, err := aiclient.NewClient(aiclient.Config{
		Endpoint:            aiConfig.RPCEndpoint,
		ServerName:          aiConfig.ServerName,
		CACert:              aiConfig.CACert,
		Timeout:             requestTimeout,
		InputWidth:          aiConfig.InputWidth,
		InputHeight:         aiConfig.InputHeight,
		IncludePose:         aiConfig.DetectionFilters.UsePose,
		ConfidenceThreshold: aiConfig.ConfidenceThreshold,
		MinBoxWidth:         aiConfig.DetectionFilters.MinBoxWidth,
		MinBoxHeight:        aiConfig.DetectionFilters.MinBoxHeight,
		MinBoxArea:          aiConfig.DetectionFilters.MinBoxArea,
		MaxAreaRatio:        aiConfig.DetectionFilters.MaxAreaRatio,
		MaxWidthRatio:       aiConfig.DetectionFilters.MaxWidthRatio,
		MaxHeightRatio:      aiConfig.DetectionFilters.MaxHeightRatio,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize shared ai client: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	if err := client.Ping(pingCtx); err != nil {
		return nil, err
	}

	detector := &RPCDetector{
		address:        aiConfig.RPCEndpoint,
		serverName:     aiConfig.ServerName,
		colorAnalysis:  aiConfig.ColorAnalysis,
		requestTimeout: requestTimeout,
		logger:         logger,
		trackPose:      aiConfig.DetectionFilters.UsePose,
		aiClient:       client,
	}

	logger.WithFields(logrus.Fields{
		"endpoint":   aiConfig.RPCEndpoint,
		"serverName": aiConfig.ServerName,
	}).Info("Connected to RPC detector endpoint")

	return detector, nil
}

func (hd *RPCDetector) DetectHumans(frame image.Image) ([]Detection, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hd.requestTimeout)
	defer cancel()

	sharedDets, _, err := hd.aiClient.DetectImage(ctx, frame, "")
	if err != nil {
		return nil, fmt.Errorf("rpc detector request failed: %w", err)
	}

	detections := make([]Detection, 0, len(sharedDets))
	for _, sd := range sharedDets {
		det := Detection{
			BoundingBox: sd.BoundingBox,
			Confidence:  sd.Confidence,
			Center:      sd.Center,
		}
		if len(sd.Pose) > 0 {
			pose := make(map[string]Keypoint, len(sd.Pose))
			for name, kp := range sd.Pose {
				pose[name] = Keypoint{
					X:          kp.X,
					Y:          kp.Y,
					Confidence: kp.Confidence,
				}
			}
			AttachPoseToDetection(&det, pose)
		}
		detections = append(detections, det)
	}

	return detections, nil
}

func (hd *RPCDetector) Close() error {
	hd.logger.Info("Closed RPC detector client")
	return nil
}

func (hd *RPCDetector) cropFrameForDetection(frame image.Image, cameraType startup.CameraType) image.Image {
	viewport := DetectionViewport(frame.Bounds().Dx(), frame.Bounds().Dy(), startup.CameraType(cameraType))
	if viewport.Dx() == frame.Bounds().Dx() && viewport.Dy() == frame.Bounds().Dy() {
		return frame
	}
	cropped := image.NewRGBA(image.Rect(0, 0, viewport.Dx(), viewport.Dy()))
	draw.Draw(cropped, cropped.Bounds(), frame, viewport.Min, draw.Src)
	return cropped
}

func (hd *RPCDetector) ProcessFrame(imageFrame image.Image) (Detection, image.Point, string, error) {
	detectionFrame := hd.cropFrameForDetection(imageFrame, hd.cameraType)
	detections, err := hd.DetectHumans(detectionFrame)
	if err != nil {
		return Detection{}, image.Point{}, "none", nil
	}

	bestIdx := -1
	bestScore := float32(-1)
	for i, d := range detections {
		if d.Confidence > bestScore {
			bestScore = d.Confidence
			bestIdx = i
		}
	}

	if bestIdx < 0 {
		return Detection{}, image.Point{}, "none", nil
	}

	target := detections[bestIdx]
	if hd.colorAnalysis.Enabled {
		mode := hd.colorAnalysis.Mode
		if mode == "" {
			mode = ColorModeDominant
		}
		if colorName, ok := AnalyzeDetectionColor(detectionFrame, target.BoundingBox, mode, hd.colorAnalysis.SampleStep); ok {
			target.DominantColor = colorName
			target.ColorMode = mode
		}
	}

	if hd.trackPose {
		if wrist, ok := target.Pose[PoseKeyLeftWrist]; ok {
			normalizedWristCenter := image.Point{
				X: target.BoundingBox.Min.X + int(wrist.X*float32(target.BoundingBox.Dx())),
				Y: target.BoundingBox.Min.Y + int(wrist.Y*float32(target.BoundingBox.Dy())),
			}
			return target, normalizedWristCenter, "left-wrist", nil
		}
		hd.logger.Debug("Pose tracking enabled but left wrist keypoint not found")
	}

	hd.logger.Debug("Pose tracking disabled, using bounding box center")
	center := image.Pt(target.BoundingBox.Min.X+target.BoundingBox.Dx()/2, target.BoundingBox.Min.Y+target.BoundingBox.Dy()/2)
	return target, center, "bbox-center", nil
}
