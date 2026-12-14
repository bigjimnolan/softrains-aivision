package aiclient

import (
	"encoding/json"
	"fmt"
	"image"
	"time"
)

const (
	// SchemaV1 is the wire protocol schema identifier for SoftRains RPC messages.
	SchemaV1 = "softrains-rpc-v1"

	// DefaultInputWidth and DefaultInputHeight match the Coral TPU / detector input tensor dimensions.
	DefaultInputWidth  = 300
	DefaultInputHeight = 300

	// DefaultTimeout is the default network timeout for AI RPC calls.
	DefaultTimeout = 10 * time.Second

	// DefaultMaxResponseBytes caps the line-delimited JSON response size.
	DefaultMaxResponseBytes = 256 * 1024

	// PoseKeyLeftWrist is the COCO keypoint name for the left wrist.
	PoseKeyLeftWrist = "left_wrist"
)

// Config configures a Client connection to the SoftRains AI image processor.
type Config struct {
	Endpoint            string        `json:"rpcEndpoint"`
	ServerName          string        `json:"serverName"`
	CACert              string        `json:"caCert,omitempty"`
	ClientCert          string        `json:"clientCert,omitempty"`
	ClientKey           string        `json:"clientKey,omitempty"`
	Timeout             time.Duration `json:"-"`
	TimeoutMs           int           `json:"timeoutMs,omitempty"`
	MaxResponseBytes    int           `json:"maxResponseBytes,omitempty"`
	InputWidth          int           `json:"inputWidth,omitempty"`
	InputHeight         int           `json:"inputHeight,omitempty"`
	IncludePose         bool          `json:"usePose,omitempty"`
	ConfidenceThreshold float32       `json:"confidenceThreshold,omitempty"`
	MinBoxWidth         int           `json:"minBoxWidth,omitempty"`
	MinBoxHeight        int           `json:"minBoxHeight,omitempty"`
	MinBoxArea          int           `json:"minBoxArea,omitempty"`
	MaxAreaRatio        float32       `json:"maxAreaRatio,omitempty"`
	MaxWidthRatio       float32       `json:"maxWidthRatio,omitempty"`
	MaxHeightRatio      float32       `json:"maxHeightRatio,omitempty"`
}

// EffectiveTimeout returns Timeout, falling back to TimeoutMs and finally DefaultTimeout.
func (c Config) EffectiveTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	if c.TimeoutMs > 0 {
		return time.Duration(c.TimeoutMs) * time.Millisecond
	}
	return DefaultTimeout
}

// FilterCriteria contains bounding-box and confidence filters applied to raw model detections.
type FilterCriteria struct {
	ConfidenceThreshold float32
	MinBoxWidth         int
	MinBoxHeight        int
	MinBoxArea          int
	MaxAreaRatio        float32
	MaxWidthRatio       float32
	MaxHeightRatio      float32
}

// Envelope represents the SoftRains RPC v1 response envelope.
type Envelope struct {
	Schema    string          `json:"schema"`
	Service   string          `json:"service"`
	Command   string          `json:"command"`
	RequestID string          `json:"request_id,omitempty"`
	Success   bool            `json:"success"`
	Error     string          `json:"error,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// Keypoint is a single pose landmark with normalized coordinates.
type Keypoint struct {
	X          float32 `json:"x"`
	Y          float32 `json:"y"`
	Confidence float32 `json:"confidence"`
}

// Pose maps COCO keypoint names to Keypoint coordinates.
type Pose map[string]Keypoint

// RawDetection is a single normalized detection returned by the AI image processor.
type RawDetection struct {
	ClassID    int     `json:"class_id"`
	Confidence float32 `json:"confidence"`
	X          float32 `json:"x"`
	Y          float32 `json:"y"`
	Width      float32 `json:"width"`
	Height     float32 `json:"height"`
	Pose       *Pose   `json:"pose,omitempty"`
}

// DetectResponse is the decoded payload returned by the AI image processor.
type DetectResponse struct {
	Detections    []RawDetection `json:"detections"`
	Count         int            `json:"count"`
	PoseEnabled   bool           `json:"pose_enabled"`
	PoseRequested bool           `json:"pose_requested"`
	Error         string         `json:"error,omitempty"`
}

// Detection is a filtered detection mapped into the source frame's pixel coordinates.
type Detection struct {
	ClassID     int             `json:"class_id"`
	BoundingBox image.Rectangle `json:"bounding_box"`
	Confidence  float32         `json:"confidence"`
	Center      image.Point     `json:"center"`
	Pose        Pose            `json:"pose,omitempty"`
}

// NormalizeResponse accepts either a strict softrains-rpc-v1 Envelope or a legacy flat JSON response.
func NormalizeResponse(raw []byte, defaultService, defaultCommand, defaultRequestID string) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Command != "" && env.Schema != "" {
		if env.Service == "" {
			env.Service = defaultService
		}
		if env.RequestID == "" {
			env.RequestID = defaultRequestID
		}
		if len(env.Result) == 0 && env.Error == "" {
			env.Result = json.RawMessage(raw)
		}
		return env, nil
	}

	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return Envelope{}, fmt.Errorf("parse response json: %w", err)
	}

	env = Envelope{
		Schema:    SchemaV1,
		Service:   defaultService,
		Command:   defaultCommand,
		RequestID: defaultRequestID,
		Success:   true,
		Result:    json.RawMessage(raw),
	}
	if v, ok := generic["success"].(bool); ok {
		env.Success = v
	}
	if v, ok := generic["error"].(string); ok && v != "" {
		env.Success = false
		env.Error = v
	}
	return env, nil
}
