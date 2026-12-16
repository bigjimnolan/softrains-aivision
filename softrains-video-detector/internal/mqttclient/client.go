package mqttclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	aiclient "softrains-detector-ai-client"
)

const (
	defaultPort         = "8883"
	defaultKeepAliveSec = 30
	defaultTimeout      = 5 * time.Second

	pktTypeConnect    = 1
	pktTypeConnAck    = 2
	pktTypePublish    = 3
	pktTypePubAck     = 4
	pktTypePingReq    = 12
	pktTypePingResp   = 13
	pktTypeDisconnect = 14
)

// Config configures a TLS-only MQTT 3.1.1 client.
type Config struct {
	Broker       string        `json:"broker"`
	Topic        string        `json:"topic"`
	ClientID     string        `json:"client_id,omitempty"`
	Username     string        `json:"username,omitempty"`
	Password     string        `json:"password,omitempty"`
	QoS          byte          `json:"qos,omitempty"`
	Retain       bool          `json:"retain,omitempty"`
	KeepAliveSec int           `json:"keep_alive_sec,omitempty"`
	TimeoutMs    int           `json:"timeout_ms,omitempty"`
	ServerName   string        `json:"server_name,omitempty"`
	CACert       string        `json:"-"`
	ClientCert   string        `json:"-"`
	ClientKey    string        `json:"-"`
	Timeout      time.Duration `json:"-"`
}

// EffectiveTimeout returns the configured network timeout.
func (c Config) EffectiveTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	if c.TimeoutMs > 0 {
		return time.Duration(c.TimeoutMs) * time.Millisecond
	}
	return defaultTimeout
}

// Client is a thread-safe, TLS-enforced MQTT 3.1.1 publisher.
type Client struct {
	cfg       Config
	address   string
	tlsConfig *tls.Config
	timeout   time.Duration
	keepAlive uint16

	mu         sync.Mutex
	conn       *tls.Conn
	reader     *bufio.Reader
	nextPktID  uint16
	lastActive time.Time
}

// ParseBrokerTLS validates a broker URL/address and ensures no plaintext scheme is used.
// Accepted schemes: tls://, ssl://, mqtts://, https://, or bare host:port (always dialed over TLS).
// Plaintext schemes (tcp://, mqtt://, http://, ws://) are explicitly rejected.
func ParseBrokerTLS(raw string) (address string, host string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("mqtt broker address is required")
	}

	if strings.Contains(trimmed, "://") {
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil {
			return "", "", fmt.Errorf("invalid mqtt broker URL %q: %w", trimmed, parseErr)
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "tls", "ssl", "mqtts", "https":
			// Allowed TLS schemes.
		case "tcp", "mqtt", "http", "ws":
			return "", "", fmt.Errorf("mqtt requires TLS; plaintext scheme %q in %q is not allowed", scheme, trimmed)
		default:
			return "", "", fmt.Errorf("unsupported mqtt broker scheme %q (use tls://, mqtts://, ssl://, or https://)", scheme)
		}
		if u.Host == "" {
			return "", "", fmt.Errorf("mqtt broker URL %q is missing host", trimmed)
		}
		h, p, splitErr := net.SplitHostPort(u.Host)
		if splitErr != nil {
			// No explicit port provided.
			return net.JoinHostPort(u.Host, defaultPort), u.Host, nil
		}
		if h == "" || p == "" {
			return "", "", fmt.Errorf("invalid mqtt broker host:port %q", u.Host)
		}
		return net.JoinHostPort(h, p), h, nil
	}

	h, p, splitErr := net.SplitHostPort(trimmed)
	if splitErr != nil {
		return net.JoinHostPort(trimmed, defaultPort), trimmed, nil
	}
	if h == "" || p == "" {
		return "", "", fmt.Errorf("invalid mqtt broker host:port %q", trimmed)
	}
	return net.JoinHostPort(h, p), h, nil
}

// NewClient creates a TLS-only MQTT client sharing the provided CA/mTLS certificate settings.
func NewClient(cfg Config) (*Client, error) {
	_, host, err := ParseBrokerTLS(cfg.Broker)
	if err != nil {
		return nil, err
	}
	if cfg.QoS > 1 {
		return nil, fmt.Errorf("unsupported mqtt qos %d (supported: 0 or 1)", cfg.QoS)
	}

	serverName := cfg.ServerName
	if serverName == "" {
		serverName = host
	}
	tlsCfg, err := aiclient.NewTLSConfig(serverName, cfg.CACert, cfg.ClientCert, cfg.ClientKey)
	if err != nil {
		return nil, fmt.Errorf("mqtt tls config: %w", err)
	}
	return NewClientWithTLS(cfg, tlsCfg)
}

// NewClientWithTLS creates a TLS-only MQTT client using a caller-supplied *tls.Config.
func NewClientWithTLS(cfg Config, tlsCfg *tls.Config) (*Client, error) {
	addr, _, err := ParseBrokerTLS(cfg.Broker)
	if err != nil {
		return nil, err
	}
	if tlsCfg == nil {
		return nil, fmt.Errorf("mqtt requires a non-nil TLS configuration")
	}
	if cfg.QoS > 1 {
		return nil, fmt.Errorf("unsupported mqtt qos %d (supported: 0 or 1)", cfg.QoS)
	}

	if cfg.ClientID == "" {
		cfg.ClientID = fmt.Sprintf("softrains-imagescanner-%d", time.Now().UnixNano()%100000)
	}
	ka := cfg.KeepAliveSec
	if ka <= 0 {
		ka = defaultKeepAliveSec
	}
	if ka > 65535 {
		ka = 65535
	}

	return &Client{
		cfg:       cfg,
		address:   addr,
		tlsConfig: tlsCfg,
		timeout:   cfg.EffectiveTimeout(),
		keepAlive: uint16(ka),
		nextPktID: 1,
	}, nil
}

// Address returns the resolved host:port of the MQTT broker.
func (c *Client) Address() string { return c.address }

// ServerName returns the TLS SNI server name used for verification.
func (c *Client) ServerName() string { return c.tlsConfig.ServerName }

// Connect establishes a TLS connection and performs the MQTT 3.1.1 CONNECT/CONNACK handshake.
// Returns an error if the remote endpoint does not support TLS or rejects the MQTT session.
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectLocked(ctx)
}

// Publish sends payload to topic over TLS (reconnecting once over TLS if the socket was closed).
func (c *Client) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == "" {
		topic = c.cfg.Topic
	}
	if topic == "" {
		return fmt.Errorf("mqtt topic is required")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn == nil {
		if err := c.connectLocked(ctx); err != nil {
			return err
		}
	} else if c.keepAlive > 0 && time.Since(c.lastActive) >= time.Duration(c.keepAlive)*time.Second/2 {
		// Send keepalive ping before publishing on an idle connection; reconnect if stale.
		if err := c.pingLocked(ctx); err != nil {
			c.closeConnLocked()
			if connErr := c.connectLocked(ctx); connErr != nil {
				return connErr
			}
		}
	}

	err := c.publishLocked(ctx, topic, payload)
	if err != nil {
		// Reconnect once over TLS and retry publish in case the broker closed an idle connection.
		c.closeConnLocked()
		if connErr := c.connectLocked(ctx); connErr != nil {
			return fmt.Errorf("mqtt reconnect failed: %w (original publish error: %v)", connErr, err)
		}
		if retryErr := c.publishLocked(ctx, topic, payload); retryErr != nil {
			c.closeConnLocked()
			return retryErr
		}
	}
	return nil
}

// Close sends an MQTT DISCONNECT packet and closes the underlying TLS connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = c.conn.Write([]byte{pktTypeDisconnect << 4, 0x00})
	return c.closeConnLocked()
}

func (c *Client) connectLocked(ctx context.Context) error {
	c.closeConnLocked()

	timeout := c.effectiveCallTimeout(ctx)
	dialer := &net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", c.address)
	if err != nil {
		return fmt.Errorf("mqtt dial %s: %w", c.address, err)
	}

	tlsConn := tls.Client(rawConn, c.tlsConfig.Clone())
	hsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := tlsConn.HandshakeContext(hsCtx); err != nil {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt TLS handshake with %s failed (TLS is required): %w", c.address, err)
	}

	state := tlsConn.ConnectionState()
	if !state.HandshakeComplete || state.Version < tls.VersionTLS12 {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt connection to %s did not establish TLS >= 1.2", c.address)
	}

	deadline := c.callDeadline(ctx)
	if err := tlsConn.SetDeadline(deadline); err != nil {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt set deadline: %w", err)
	}

	connectPkt := encodeConnectPacket(c.cfg.ClientID, c.cfg.Username, c.cfg.Password, c.keepAlive)
	if _, err := tlsConn.Write(connectPkt); err != nil {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt write CONNECT: %w", err)
	}

	reader := bufio.NewReader(tlsConn)
	pktType, _, body, err := readPacket(reader)
	if err != nil {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt read CONNACK: %w", err)
	}
	if pktType != pktTypeConnAck || len(body) < 2 {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt expected CONNACK, got packet type %d (len %d)", pktType, len(body))
	}
	if body[1] != 0x00 {
		_ = tlsConn.Close()
		return fmt.Errorf("mqtt broker rejected connection: %s (code %d)", connAckError(body[1]), body[1])
	}

	_ = tlsConn.SetDeadline(time.Time{})
	c.conn = tlsConn
	c.reader = reader
	c.lastActive = time.Now()
	return nil
}

func (c *Client) publishLocked(ctx context.Context, topic string, payload []byte) error {
	if c.conn == nil {
		return errors.New("mqtt not connected")
	}
	if err := c.conn.SetDeadline(c.callDeadline(ctx)); err != nil {
		return err
	}
	defer func() {
		if c.conn != nil {
			_ = c.conn.SetDeadline(time.Time{})
		}
	}()

	var pktID uint16
	if c.cfg.QoS == 1 {
		pktID = c.nextPktID
		c.nextPktID++
		if c.nextPktID == 0 {
			c.nextPktID = 1
		}
	}

	pkt, err := encodePublishPacket(topic, payload, c.cfg.QoS, c.cfg.Retain, pktID)
	if err != nil {
		return err
	}
	if _, err := c.conn.Write(pkt); err != nil {
		return fmt.Errorf("mqtt write PUBLISH: %w", err)
	}

	if c.cfg.QoS == 1 {
		for {
			pktType, _, body, err := readPacket(c.reader)
			if err != nil {
				return fmt.Errorf("mqtt read PUBACK: %w", err)
			}
			if pktType == pktTypePingResp {
				continue
			}
			if pktType != pktTypePubAck || len(body) < 2 {
				return fmt.Errorf("mqtt expected PUBACK, got packet type %d", pktType)
			}
			ackID := binary.BigEndian.Uint16(body[:2])
			if ackID != pktID {
				return fmt.Errorf("mqtt PUBACK packet id mismatch: got %d, want %d", ackID, pktID)
			}
			break
		}
	}

	c.lastActive = time.Now()
	return nil
}

func (c *Client) pingLocked(ctx context.Context) error {
	if c.conn == nil {
		return errors.New("mqtt not connected")
	}
	if err := c.conn.SetDeadline(c.callDeadline(ctx)); err != nil {
		return err
	}
	defer func() {
		if c.conn != nil {
			_ = c.conn.SetDeadline(time.Time{})
		}
	}()

	if _, err := c.conn.Write([]byte{pktTypePingReq << 4, 0x00}); err != nil {
		return err
	}
	pktType, _, _, err := readPacket(c.reader)
	if err != nil {
		return err
	}
	if pktType != pktTypePingResp {
		return fmt.Errorf("mqtt expected PINGRESP, got packet type %d", pktType)
	}
	c.lastActive = time.Now()
	return nil
}

func (c *Client) closeConnLocked() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.reader = nil
	return err
}

func (c *Client) effectiveCallTimeout(ctx context.Context) time.Duration {
	timeout := c.timeout
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	return timeout
}

func (c *Client) callDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(c.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	return deadline
}

func encodeConnectPacket(clientID, username, password string, keepAlive uint16) []byte {
	var body bytes.Buffer
	// Protocol Name "MQTT" + Protocol Level 4 (MQTT 3.1.1)
	writeMQTTString(&body, "MQTT")
	body.WriteByte(0x04)

	var flags byte = 0x02 // Clean Session
	if username != "" {
		flags |= 0x80
	}
	if password != "" {
		flags |= 0x40
	}
	body.WriteByte(flags)
	_ = binary.Write(&body, binary.BigEndian, keepAlive)

	writeMQTTString(&body, clientID)
	if username != "" {
		writeMQTTString(&body, username)
	}
	if password != "" {
		writeMQTTString(&body, password)
	}

	return wrapFixedHeader(pktTypeConnect<<4, body.Bytes())
}

func encodePublishPacket(topic string, payload []byte, qos byte, retain bool, pktID uint16) ([]byte, error) {
	if len(topic) > 65535 {
		return nil, fmt.Errorf("mqtt topic too long (%d bytes)", len(topic))
	}
	var body bytes.Buffer
	writeMQTTString(&body, topic)
	if qos == 1 {
		_ = binary.Write(&body, binary.BigEndian, pktID)
	}
	body.Write(payload)

	var header byte = pktTypePublish << 4
	header |= (qos & 0x03) << 1
	if retain {
		header |= 0x01
	}
	return wrapFixedHeader(header, body.Bytes()), nil
}

func writeMQTTString(buf *bytes.Buffer, s string) {
	_ = binary.Write(buf, binary.BigEndian, uint16(len(s)))
	buf.WriteString(s)
}

func wrapFixedHeader(firstByte byte, body []byte) []byte {
	var out bytes.Buffer
	out.WriteByte(firstByte)
	rem := len(body)
	for {
		encoded := byte(rem % 128)
		rem /= 128
		if rem > 0 {
			encoded |= 0x80
		}
		out.WriteByte(encoded)
		if rem == 0 {
			break
		}
	}
	out.Write(body)
	return out.Bytes()
}

func readPacket(r *bufio.Reader) (pktType byte, flags byte, body []byte, err error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, nil, err
	}
	pktType = first >> 4
	flags = first & 0x0F

	// Decode MQTT variable-length remaining length (up to 4 bytes).
	multiplier := 1
	remaining := 0
	for i := 0; i < 4; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, 0, nil, err
		}
		remaining += int(b&0x7F) * multiplier
		if (b & 0x80) == 0 {
			break
		}
		multiplier *= 128
		if i == 3 {
			return 0, 0, nil, fmt.Errorf("malformed MQTT remaining length")
		}
	}

	if remaining > 4*1024*1024 {
		return 0, 0, nil, fmt.Errorf("MQTT packet too large (%d bytes)", remaining)
	}
	if remaining > 0 {
		body = make([]byte, remaining)
		if _, err := io.ReadFull(r, body); err != nil {
			return 0, 0, nil, err
		}
	}
	return pktType, flags, body, nil
}

func connAckError(code byte) string {
	switch code {
	case 1:
		return "unacceptable protocol version"
	case 2:
		return "identifier rejected"
	case 3:
		return "server unavailable"
	case 4:
		return "bad username or password"
	case 5:
		return "not authorized"
	default:
		return "unknown error"
	}
}
