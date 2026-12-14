package discovery

import "time"

// ScanResult is the top-level JSON document emitted by the discovery utility.
type ScanResult struct {
	CIDR           string   `json:"cidr"`
	ScannedHosts   int      `json:"scanned_hosts"`
	ScanDurationMs int64    `json:"scan_duration_ms"`
	Timestamp      string   `json:"timestamp"`
	CameraCount    int      `json:"camera_count"`
	ActiveCount    int      `json:"active_count"`
	Cameras        []Camera `json:"cameras"`
}

// Camera aggregates metadata discovered across active probes, multicast protocols, ARP/DNS,
// stream enumeration, and JPEG snapshot verification.
type Camera struct {
	IP               string          `json:"ip"`
	MAC              string          `json:"mac,omitempty"`
	MACVendor        string          `json:"mac_vendor,omitempty"`
	Hostname         string          `json:"hostname,omitempty"`
	Vendor           string          `json:"vendor,omitempty"`
	Model            string          `json:"model,omitempty"`
	Name             string          `json:"name,omitempty"`
	Serial           string          `json:"serial,omitempty"`
	Firmware         string          `json:"firmware,omitempty"`
	Active           bool            `json:"active"`
	CaptureMode      string          `json:"capture_mode,omitempty"`
	HasWebUI         bool            `json:"has_web_ui"`
	RTSPEnabled      bool            `json:"rtsp_enabled"`
	DiscoveryMethods []string        `json:"discovery_methods"`
	OpenPorts        []int           `json:"open_ports,omitempty"`
	Capture          *CaptureInfo    `json:"capture,omitempty"`
	Streams          []StreamProfile `json:"streams,omitempty"`
	RTSP             *RTSPInfo       `json:"rtsp,omitempty"`
	HTTP             *HTTPInfo       `json:"http,omitempty"`
	ONVIF            *ONVIFInfo      `json:"onvif,omitempty"`
	Dahua            *DahuaInfo      `json:"dahua,omitempty"`
}

// CaptureInfo describes how a verified JPEG screengrab was obtained (or why capture failed).
type CaptureInfo struct {
	Method      string `json:"method"`
	URL         string `json:"url,omitempty"`
	Command     string `json:"command,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	SizeBytes   int    `json:"size_bytes,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	SavedPath   string `json:"saved_path,omitempty"`
	Error       string `json:"error,omitempty"`
}

// StreamProfile represents an enabled video stream / channel / subtype discovered on a camera.
type StreamProfile struct {
	Name        string `json:"name,omitempty"`
	Channel     int    `json:"channel,omitempty"`
	Subtype     *int   `json:"subtype,omitempty"`
	RTSPURL     string `json:"rtsp_url"`
	SnapshotURL string `json:"snapshot_url,omitempty"`
	Codec       string `json:"codec,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	FPS         int    `json:"fps,omitempty"`
	Source      string `json:"source"`

	// Unexported raw URIs (may carry camera-generated auth query params) used only for live probing.
	rawRTSPURL     string
	rawSnapshotURL string
}

// RTSPInfo holds metadata retrieved from probing an RTSP port.
type RTSPInfo struct {
	Port          int      `json:"port"`
	Status        string   `json:"status,omitempty"`
	Server        string   `json:"server,omitempty"`
	AuthRequired  bool     `json:"auth_required"`
	AuthScheme    string   `json:"auth_scheme,omitempty"`
	AuthRealm     string   `json:"auth_realm,omitempty"`
	Methods       []string `json:"methods,omitempty"`
	SuggestedURLs []string `json:"suggested_urls,omitempty"`
}

// HTTPInfo holds metadata retrieved from probing an HTTP/HTTPS web interface.
type HTTPInfo struct {
	URL        string `json:"url"`
	Port       int    `json:"port"`
	TLS        bool   `json:"tls,omitempty"`
	StatusCode int    `json:"status_code"`
	Server     string `json:"server,omitempty"`
	Title      string `json:"title,omitempty"`
	AuthHeader string `json:"auth_header,omitempty"`
}

// ONVIFInfo holds metadata discovered via WS-Discovery multicast.
type ONVIFInfo struct {
	XAddrs   []string `json:"xaddrs,omitempty"`
	Types    []string `json:"types,omitempty"`
	Hardware string   `json:"hardware,omitempty"`
	Name     string   `json:"name,omitempty"`
	Location string   `json:"location,omitempty"`
	UUID     string   `json:"uuid,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

// DahuaInfo holds metadata discovered via Dahua/Amcrest UDP discovery (port 37810).
type DahuaInfo struct {
	DeviceType  string `json:"device_type,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
	SerialNo    string `json:"serial_no,omitempty"`
	Version     string `json:"version,omitempty"`
	MachineName string `json:"machine_name,omitempty"`
	HTTPPort    int    `json:"http_port,omitempty"`
	TCPPort     int    `json:"tcp_port,omitempty"`
	MAC         string `json:"mac,omitempty"`
}

// Credential holds authentication and optional endpoint overrides for camera probing.
type Credential struct {
	Username     string   `json:"username"`
	Password     string   `json:"password"`
	SnapshotURLs []string `json:"snapshot_urls,omitempty"`
	RTSPPaths    []string `json:"rtsp_paths,omitempty"`
}

// CredentialStore maps host/vendor/default credentials loaded from JSON or CLI flags.
type CredentialStore struct {
	Default *Credential           `json:"default,omitempty"`
	Vendors map[string]Credential `json:"vendors,omitempty"`
	Hosts   map[string]Credential `json:"hosts,omitempty"`
}

// Options controls discovery, stream enumeration, and snapshot capture behavior.
type Options struct {
	CIDR             string
	Timeout          time.Duration
	MulticastTimeout time.Duration
	CaptureTimeout   time.Duration
	Concurrency      int
	EnableMulticast  bool
	IncludeAll       bool
	ProbeCapture     bool
	ProbeStreams     bool
	Credentials      *CredentialStore
	SaveDir          string
	FFmpegPath       string
}
