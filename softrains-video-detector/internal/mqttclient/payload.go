package mqttclient

// DetectionPayload is the standardized, connector-agnostic MQTT detection payload.
// External connectors can publish this JSON directly (e.g. on "softrains/detections"),
// and Frigate events are adapted into this model.
type DetectionPayload struct {
	ID            string   `json:"id"`
	Camera        string   `json:"camera"`
	Label         string   `json:"label"`
	Zones         []string `json:"zones,omitempty"`
	Confidence    float64  `json:"confidence,omitempty"`
	Box           []int    `json:"box,omitempty"`        // [x1, y1, x2, y2] in pixels
	FrameSize     []int    `json:"frame_size,omitempty"` // [width, height] of box coordinate space
	FalsePositive bool     `json:"false_positive,omitempty"`
	Timestamp     string   `json:"timestamp,omitempty"` // RFC3339; defaults to receive time
}
