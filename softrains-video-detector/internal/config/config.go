package config

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	aiclient "softrains-detector-ai-client"
	"softrains-video-detector/internal/discovery"
	"softrains-video-detector/internal/mqttclient"
)

const (
	DefaultPollIntervalMs             = 1000
	DefaultCaptureTimeoutMs           = 8000
	DefaultMotionSampleWidth          = 64
	DefaultMotionSampleHeight         = 36
	DefaultPixelDiffThreshold         = 20
	DefaultChangedPercentThreshold    = 1.5
	DefaultMinPoseConfidence          = float32(0.5)
	DefaultMinPoseKeypoints           = 1
	DefaultViewerWidth                = 1920
	DefaultViewerHeight               = 1080
	DefaultViewerRefreshMs            = 100
	DefaultViewerTitle                = "SoftRains Detection Viewer"
	DefaultViewerDetectionHoldMinutes = 60
	DefaultStreamPort                 = 8090
	DefaultStreamPath                 = "/stream"
	DefaultStreamFPS                  = 2
	DefaultStreamJPEGQuality          = 85
	DefaultMQTTBroker                 = "https://cam2hub.local:1884"
	DefaultMQTTTopic                  = "softrains/detections"
	DefaultMQTTClientID               = "softrains-video-detector"
	DefaultMQTTKeepAliveSec           = 30
	DefaultMQTTTimeoutMs              = 5000
)

// Config is the unified application configuration shared across subcommands.
type Config struct {
	PollIntervalMs             int                `json:"poll_interval_ms"`
	CaptureTimeoutMs           int                `json:"capture_timeout_ms"`
	DiscoveryCIDR              string             `json:"discovery_cidr,omitempty"`
	RediscoveryIntervalMinutes int                `json:"rediscovery_interval_minutes,omitempty"`
	CamerasFile                string             `json:"cameras_file,omitempty"`
	CredentialsFile            string             `json:"credentials_file,omitempty"`
	FFmpegPath                 string             `json:"ffmpeg_path,omitempty"`
	SaveDetectionsDir          string             `json:"save_detections_dir,omitempty"`
	RequireValidPose           bool               `json:"require_valid_pose"`
	MinPoseConfidence          float32            `json:"min_pose_confidence,omitempty"`
	MinPoseKeypoints           int                `json:"min_pose_keypoints,omitempty"`
	Motion                     MotionConfig       `json:"motion"`
	Viewer                     ViewerConfig       `json:"viewer"`
	Stream                     StreamConfig       `json:"stream"`
	MQTT                       MQTTConfig         `json:"mqtt"`
	AI                         aiclient.Config    `json:"ai"`
	Cameras                    []discovery.Camera `json:"cameras,omitempty"`
}

// MotionConfig tunes lightweight local frame-to-frame comparison.
type MotionConfig struct {
	Enabled                 *bool   `json:"enabled,omitempty"`
	SampleWidth             int     `json:"sample_width,omitempty"`
	SampleHeight            int     `json:"sample_height,omitempty"`
	PixelDiffThreshold      int     `json:"pixel_diff_threshold,omitempty"`
	ChangedPercentThreshold float64 `json:"changed_percent_threshold,omitempty"`
	SendFirstFrame          *bool   `json:"send_first_frame,omitempty"`
}

// ViewerConfig configures the split-screen detection viewer window.
type ViewerConfig struct {
	Enabled              bool   `json:"enabled"`
	WindowTitle          string `json:"window_title,omitempty"`
	Width                int    `json:"width,omitempty"`
	Height               int    `json:"height,omitempty"`
	RefreshMs            int    `json:"refresh_ms,omitempty"`
	DetectionHoldMinutes int    `json:"detection_hold_minutes,omitempty"`
	ClearAfterSec        int    `json:"clear_after_seconds,omitempty"`
}

// StreamConfig configures hosting the split-screen viewer output as a live HTTP MJPEG stream on this host.
type StreamConfig struct {
	Enabled     bool   `json:"enabled"`
	ListenAddr  string `json:"listen_addr,omitempty"`
	Port        int    `json:"port,omitempty"`
	Path        string `json:"path,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	FPS         int    `json:"fps,omitempty"`
	JPEGQuality int    `json:"jpeg_quality,omitempty"`
}

// EffectiveListenAddr returns the host:port address to bind (preferring ListenAddr, then Port, then :8090).
func (s StreamConfig) EffectiveListenAddr() string {
	if s.ListenAddr != "" {
		return s.ListenAddr
	}
	if s.Port > 0 {
		return fmt.Sprintf(":%d", s.Port)
	}
	return fmt.Sprintf(":%d", DefaultStreamPort)
}

// MQTTConfig configures MQTT publishing of detections over TLS (sharing the RPC cert config from AI by default).
type MQTTConfig struct {
	Enabled          bool   `json:"enabled"`
	Broker           string `json:"broker"`
	ServerName       string `json:"serverName,omitempty"`
	ServerNameLegacy string `json:"server_name,omitempty"`
	CACert           string `json:"caCert,omitempty"`
	ClientCert       string `json:"clientCert,omitempty"`
	ClientKey        string `json:"clientKey,omitempty"`
	Topic            string `json:"topic"`
	ClientID         string `json:"client_id,omitempty"`
	Username         string `json:"username,omitempty"`
	Password         string `json:"password,omitempty"`
	QoS              byte   `json:"qos,omitempty"`
	Retain           bool   `json:"retain,omitempty"`
	KeepAliveSec     int    `json:"keep_alive_sec,omitempty"`
	TimeoutMs        int    `json:"timeout_ms,omitempty"`
}

// IsEnabled returns whether motion gating is active (defaults to true).
func (m MotionConfig) IsEnabled() bool {
	if m.Enabled == nil {
		return true
	}
	return *m.Enabled
}

// ShouldSendFirstFrame returns whether the initial frame for a camera (with no previous frame)
// should be forwarded to the AI processor (defaults to true).
func (m MotionConfig) ShouldSendFirstFrame() bool {
	if m.SendFirstFrame == nil {
		return true
	}
	return *m.SendFirstFrame
}

// EffectiveDetectionHold returns how long a detection image stays pinned on a camera's pane
// before resuming live image updates (defaults to 60 minutes).
func (v ViewerConfig) EffectiveDetectionHold() time.Duration {
	if v.DetectionHoldMinutes > 0 {
		return time.Duration(v.DetectionHoldMinutes) * time.Minute
	}
	if v.ClearAfterSec > 0 {
		return time.Duration(v.ClearAfterSec) * time.Second
	}
	return time.Duration(DefaultViewerDetectionHoldMinutes) * time.Minute
}

// ApplyDefaults fills in zero-valued configuration fields with safe defaults.
func (c *Config) ApplyDefaults() {
	if c.PollIntervalMs <= 0 {
		c.PollIntervalMs = DefaultPollIntervalMs
	}
	if c.CaptureTimeoutMs <= 0 {
		c.CaptureTimeoutMs = DefaultCaptureTimeoutMs
	}
	if c.FFmpegPath == "" {
		c.FFmpegPath = "ffmpeg"
	}
	if c.Motion.SampleWidth <= 0 {
		c.Motion.SampleWidth = DefaultMotionSampleWidth
	}
	if c.Motion.SampleHeight <= 0 {
		c.Motion.SampleHeight = DefaultMotionSampleHeight
	}
	if c.Motion.PixelDiffThreshold <= 0 {
		c.Motion.PixelDiffThreshold = DefaultPixelDiffThreshold
	}
	if c.Motion.ChangedPercentThreshold <= 0 {
		c.Motion.ChangedPercentThreshold = DefaultChangedPercentThreshold
	}
	if c.MinPoseConfidence <= 0 {
		c.MinPoseConfidence = DefaultMinPoseConfidence
	} else if c.MinPoseConfidence > 1.0 && c.MinPoseConfidence <= 100.0 {
		c.MinPoseConfidence = c.MinPoseConfidence / 100.0
	}
	if c.MinPoseKeypoints <= 0 {
		c.MinPoseKeypoints = DefaultMinPoseKeypoints
	}
	if c.RequireValidPose {
		c.AI.IncludePose = true
	}
	if c.Viewer.WindowTitle == "" {
		c.Viewer.WindowTitle = DefaultViewerTitle
	}
	if c.Viewer.Width <= 0 {
		c.Viewer.Width = DefaultViewerWidth
	}
	if c.Viewer.Height <= 0 {
		c.Viewer.Height = DefaultViewerHeight
	}
	if c.Viewer.RefreshMs <= 0 {
		c.Viewer.RefreshMs = DefaultViewerRefreshMs
	}
	if c.Viewer.DetectionHoldMinutes <= 0 && c.Viewer.ClearAfterSec <= 0 {
		c.Viewer.DetectionHoldMinutes = DefaultViewerDetectionHoldMinutes
	}
	if c.Stream.Port <= 0 && c.Stream.ListenAddr == "" {
		c.Stream.Port = DefaultStreamPort
	}
	if c.Stream.Path == "" {
		c.Stream.Path = DefaultStreamPath
	}
	if c.Stream.FPS <= 0 {
		c.Stream.FPS = DefaultStreamFPS
	}
	if c.Stream.JPEGQuality <= 0 || c.Stream.JPEGQuality > 100 {
		c.Stream.JPEGQuality = DefaultStreamJPEGQuality
	}
	if c.MQTT.Topic == "" {
		c.MQTT.Topic = DefaultMQTTTopic
	}
	if c.MQTT.ClientID == "" {
		c.MQTT.ClientID = DefaultMQTTClientID
	}
	if c.MQTT.KeepAliveSec <= 0 {
		c.MQTT.KeepAliveSec = DefaultMQTTKeepAliveSec
	}
	if c.MQTT.TimeoutMs <= 0 {
		c.MQTT.TimeoutMs = DefaultMQTTTimeoutMs
	}
}

func (c Config) PollInterval() time.Duration {
	if c.PollIntervalMs <= 0 {
		return time.Duration(DefaultPollIntervalMs) * time.Millisecond
	}
	return time.Duration(c.PollIntervalMs) * time.Millisecond
}

func (c Config) CaptureTimeout() time.Duration {
	if c.CaptureTimeoutMs <= 0 {
		return time.Duration(DefaultCaptureTimeoutMs) * time.Millisecond
	}
	return time.Duration(c.CaptureTimeoutMs) * time.Millisecond
}

// RediscoveryInterval returns the periodic LAN re-discovery interval (0 disables background re-discovery).
func (c Config) RediscoveryInterval() time.Duration {
	if c.RediscoveryIntervalMinutes <= 0 {
		return 0
	}
	return time.Duration(c.RediscoveryIntervalMinutes) * time.Minute
}

// MQTTClientConfig builds an mqttclient.Config sharing the RPC certificate files from c.AI
// while keeping the MQTT broker's own ServerName separate from c.AI.ServerName.
func (c Config) MQTTClientConfig() mqttclient.Config {
	broker := c.MQTT.Broker
	if broker == "" {
		broker = DefaultMQTTBroker
	}
	serverName := c.MQTT.ServerName
	if serverName == "" {
		serverName = c.MQTT.ServerNameLegacy
	}
	caCert := c.MQTT.CACert
	if caCert == "" {
		caCert = c.AI.CACert
	}
	clientCert := c.MQTT.ClientCert
	if clientCert == "" {
		clientCert = c.AI.ClientCert
	}
	clientKey := c.MQTT.ClientKey
	if clientKey == "" {
		clientKey = c.AI.ClientKey
	}
	return mqttclient.Config{
		Broker:       broker,
		Topic:        c.MQTT.Topic,
		ClientID:     c.MQTT.ClientID,
		Username:     c.MQTT.Username,
		Password:     c.MQTT.Password,
		QoS:          c.MQTT.QoS,
		Retain:       c.MQTT.Retain,
		KeepAliveSec: c.MQTT.KeepAliveSec,
		TimeoutMs:    c.MQTT.TimeoutMs,
		ServerName:   serverName,
		CACert:       caCert,
		ClientCert:   clientCert,
		ClientKey:    clientKey,
	}
}

// Load reads and parses a JSON configuration file and applies defaults.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// LoadOrDefault loads path if it exists, or returns a default-initialized Config if path does not exist.
func LoadOrDefault(path string) (Config, error) {
	if path != "" {
		if _, err := os.Stat(path); err == nil {
			return Load(path)
		} else if !os.IsNotExist(err) {
			return Config{}, err
		}
	}
	var cfg Config
	cfg.ApplyDefaults()
	return cfg, nil
}

// LoadCredentials loads a credentials.json file, auto-discovering ./credentials.json when path is empty.
func LoadCredentials(path string) (*discovery.CredentialStore, error) {
	if path == "" {
		if _, err := os.Stat("credentials.json"); err == nil {
			path = "credentials.json"
		}
	}
	if path == "" {
		return nil, nil
	}
	return discovery.LoadCredentials(path)
}

// LoadCamerasFile loads cameras from either a discover ScanResult JSON object or a JSON array of Camera objects.
func LoadCamerasFile(path string) ([]discovery.Camera, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cameras file %q: %w", path, err)
	}

	var scanRes discovery.ScanResult
	if err := json.Unmarshal(data, &scanRes); err == nil && len(scanRes.Cameras) > 0 {
		return scanRes.Cameras, nil
	}

	var cams []discovery.Camera
	if err := json.Unmarshal(data, &cams); err != nil {
		return nil, fmt.Errorf("parse cameras file %q: %w", path, err)
	}
	return cams, nil
}

// SaveScanResult atomically writes a discovery.ScanResult JSON file to path.
func SaveScanResult(path string, res *discovery.ScanResult) error {
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
