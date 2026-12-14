package aiclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net"
	"os"
	"time"
)

// Client communicates with the SoftRains AI vision processor over TLS using
// newline-delimited JSON headers followed by raw RGB24 frame bytes.
type Client struct {
	endpoint         string
	serverName       string
	tlsConfig        *tls.Config
	timeout          time.Duration
	maxResponseBytes int
	inputWidth       int
	inputHeight      int
	includePose      bool
	criteria         FilterCriteria
}

// NewTLSConfig constructs a TLS configuration using system roots plus an optional PEM CA file
// and optional client certificate/key pair for mTLS.
func NewTLSConfig(serverName, caCertPath, clientCertPath, clientKeyPath string) (*tls.Config, error) {
	if serverName == "" {
		return nil, fmt.Errorf("server name is required for TLS connection")
	}

	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}

	if caCertPath != "" {
		pemBytes, readErr := os.ReadFile(caCertPath)
		if readErr != nil {
			return nil, fmt.Errorf("read CA certificate %s: %w", caCertPath, readErr)
		}
		if ok := rootCAs.AppendCertsFromPEM(pemBytes); !ok {
			return nil, fmt.Errorf("parse CA certificate %s", caCertPath)
		}
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS13,
		ServerName: serverName,
		RootCAs:    rootCAs,
	}

	if clientCertPath != "" || clientKeyPath != "" {
		if clientCertPath == "" || clientKeyPath == "" {
			return nil, fmt.Errorf("both clientCert and clientKey are required for mTLS")
		}
		cert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
		if err != nil {
			return nil, fmt.Errorf("load client certificate/key: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

// NewClient initializes an AI vision processor client from Config.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("rpc endpoint address is required")
	}
	tlsCfg, err := NewTLSConfig(cfg.ServerName, cfg.CACert, cfg.ClientCert, cfg.ClientKey)
	if err != nil {
		return nil, err
	}
	return NewClientWithTLS(cfg, tlsCfg)
}

// NewClientWithTLS initializes an AI vision processor client with a caller-provided *tls.Config.
func NewClientWithTLS(cfg Config, tlsCfg *tls.Config) (*Client, error) {
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("rpc endpoint address is required")
	}
	if tlsCfg == nil {
		return nil, fmt.Errorf("tls config is required")
	}

	inputW := cfg.InputWidth
	if inputW <= 0 {
		inputW = DefaultInputWidth
	}
	inputH := cfg.InputHeight
	if inputH <= 0 {
		inputH = DefaultInputHeight
	}
	maxResp := cfg.MaxResponseBytes
	if maxResp <= 0 {
		maxResp = DefaultMaxResponseBytes
	}

	return &Client{
		endpoint:         cfg.Endpoint,
		serverName:       cfg.ServerName,
		tlsConfig:        tlsCfg,
		timeout:          cfg.EffectiveTimeout(),
		maxResponseBytes: maxResp,
		inputWidth:       inputW,
		inputHeight:      inputH,
		includePose:      cfg.IncludePose,
		criteria: FilterCriteria{
			ConfidenceThreshold: cfg.ConfidenceThreshold,
			MinBoxWidth:         cfg.MinBoxWidth,
			MinBoxHeight:        cfg.MinBoxHeight,
			MinBoxArea:          cfg.MinBoxArea,
			MaxAreaRatio:        cfg.MaxAreaRatio,
			MaxWidthRatio:       cfg.MaxWidthRatio,
			MaxHeightRatio:      cfg.MaxHeightRatio,
		},
	}, nil
}

// Endpoint returns the configured RPC host:port address.
func (c *Client) Endpoint() string { return c.endpoint }

// ServerName returns the configured TLS SNI server name.
func (c *Client) ServerName() string { return c.serverName }

// Ping verifies TCP + TLS connectivity to the AI processor endpoint.
func (c *Client) Ping(ctx context.Context) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("cannot connect to AI processor at %s: %w", c.endpoint, err)
	}
	return conn.Close()
}

// DetectRGB24 sends raw 24-bit RGB image bytes (width*height*3) to the AI processor and returns the decoded response.
func (c *Client) DetectRGB24(ctx context.Context, width, height int, rgbBytes []byte, includePose bool, requestID string) (*DetectResponse, error) {
	expectedSize := width * height * 3
	if len(rgbBytes) != expectedSize {
		return nil, fmt.Errorf("invalid rgb payload size: expected %d, got %d", expectedSize, len(rgbBytes))
	}

	header := map[string]any{
		"width":        width,
		"height":       height,
		"format":       "rgb24",
		"include_pose": includePose,
		"schema":       SchemaV1,
		"service":      "pose",
		"command":      "detect_humans",
		"request_id":   requestID,
		"payload_size": len(rgbBytes),
	}

	raw, err := c.call(ctx, header, rgbBytes)
	if err != nil {
		return nil, err
	}

	env, err := NormalizeResponse(raw, "pose", "detect_humans", requestID)
	if err != nil {
		return nil, err
	}
	if !env.Success {
		return nil, fmt.Errorf("rpc detector returned error: %s", env.Error)
	}
	if len(env.Result) == 0 {
		return nil, fmt.Errorf("rpc detector returned empty result")
	}

	var resp DetectResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		return nil, fmt.Errorf("parse rpc detect response: %w", err)
	}
	if resp.Error != "" {
		return &resp, fmt.Errorf("rpc detector returned error: %s", resp.Error)
	}
	return &resp, nil
}

// DetectImage resizes frame to the configured input dimensions (default 300x300),
// sends RGB24 bytes to the AI processor, and returns filtered detections mapped to frame coordinates.
func (c *Client) DetectImage(ctx context.Context, frame image.Image, requestID string) ([]Detection, *DetectResponse, error) {
	if frame == nil {
		return nil, nil, fmt.Errorf("frame image is nil")
	}
	bounds := frame.Bounds()
	frameW := bounds.Dx()
	frameH := bounds.Dy()
	if frameW <= 0 || frameH <= 0 {
		return nil, nil, fmt.Errorf("frame image has invalid dimensions %dx%d", frameW, frameH)
	}

	resized := ResizeNearestRGBA(frame, c.inputWidth, c.inputHeight)
	rgbBytes := ImageToRGB24(resized)

	resp, err := c.DetectRGB24(ctx, c.inputWidth, c.inputHeight, rgbBytes, c.includePose, requestID)
	if err != nil {
		return nil, resp, err
	}

	detections := FilterDetections(resp.Detections, frameW, frameH, c.criteria)
	return detections, resp, nil
}

// DetectJPEG decodes JPEG/PNG bytes and invokes DetectImage.
func (c *Client) DetectJPEG(ctx context.Context, imgBytes []byte, requestID string) ([]Detection, *DetectResponse, error) {
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("decode image bytes: %w", err)
	}
	return c.DetectImage(ctx, img, requestID)
}

func (c *Client) call(ctx context.Context, header map[string]any, payload []byte) ([]byte, error) {
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return nil, fmt.Errorf("marshal header: %w", err)
	}

	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if _, err := conn.Write(append(headerBytes, '\n')); err != nil {
		return nil, fmt.Errorf("write header: %w", err)
	}
	if len(payload) > 0 {
		if _, err := conn.Write(payload); err != nil {
			return nil, fmt.Errorf("write payload: %w", err)
		}
	}

	reader := bufio.NewReader(conn)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("read response line: %w", err)
	}
	if len(line) > c.maxResponseBytes {
		return nil, fmt.Errorf("response exceeded max size (%d bytes)", c.maxResponseBytes)
	}
	line = bytes.TrimRight(line, "\r\n")
	return line, nil
}

func (c *Client) dial(ctx context.Context) (*tls.Conn, error) {
	timeout := c.timeout
	if dl, ok := ctx.Deadline(); ok {
		remaining := time.Until(dl)
		if remaining <= 0 {
			return nil, fmt.Errorf("context deadline already exceeded")
		}
		if remaining < timeout {
			timeout = remaining
		}
	}

	dialer := &net.Dialer{Timeout: timeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", c.endpoint, c.tlsConfig)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", c.endpoint, err)
	}

	deadline := time.Now().Add(c.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, fmt.Errorf("set deadline: %w", err)
	}
	return conn, nil
}
