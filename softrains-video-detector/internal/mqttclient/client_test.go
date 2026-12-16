package mqttclient

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func generateTestCert(t *testing.T, serverName string) (tls.Certificate, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: serverName},
		DNSNames:              []string{serverName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("x509 keypair: %v", err)
	}

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatalf("write ca: %v", err)
	}
	return tlsCert, caFile
}

func TestParseBrokerTLS(t *testing.T) {
	allowed := []struct {
		raw      string
		wantAddr string
		wantHost string
	}{
		{"https://cam2hub.local:1884", "cam2hub.local:1884", "cam2hub.local"},
		{"tls://cam2hub.local:1884", "cam2hub.local:1884", "cam2hub.local"},
		{"mqtts://cam2hub.local:8883", "cam2hub.local:8883", "cam2hub.local"},
		{"ssl://cam2hub.local:1884", "cam2hub.local:1884", "cam2hub.local"},
		{"cam2hub.local:1884", "cam2hub.local:1884", "cam2hub.local"},
	}
	for _, tc := range allowed {
		addr, host, err := ParseBrokerTLS(tc.raw)
		if err != nil {
			t.Errorf("ParseBrokerTLS(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if addr != tc.wantAddr || host != tc.wantHost {
			t.Errorf("ParseBrokerTLS(%q) = (%q,%q), want (%q,%q)", tc.raw, addr, host, tc.wantAddr, tc.wantHost)
		}
	}

	rejected := []string{
		"http://cam2hub.local:1884",
		"tcp://cam2hub.local:1883",
		"mqtt://cam2hub.local:1883",
		"ws://cam2hub.local:1884",
		"",
	}
	for _, raw := range rejected {
		if _, _, err := ParseBrokerTLS(raw); err == nil {
			t.Errorf("ParseBrokerTLS(%q) expected error, got nil", raw)
		}
	}
}

func TestClientPublishOverTLS(t *testing.T) {
	const serverName = "softrainsvision-analytics.local"
	cert, caFile := generateTestCert(t, serverName)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	defer ln.Close()

	var (
		mu       sync.Mutex
		gotTopic string
		gotBody  string
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)

		// Expect CONNECT
		pktType, _, _, err := readPacket(r)
		if err != nil || pktType != pktTypeConnect {
			return
		}
		// Send CONNACK (accepted)
		_, _ = conn.Write([]byte{pktTypeConnAck << 4, 0x02, 0x00, 0x00})

		// Expect PUBLISH QoS 1
		pktType, flags, body, err := readPacket(r)
		if err != nil || pktType != pktTypePublish {
			return
		}
		qos := (flags >> 1) & 0x03
		topicLen := int(binary.BigEndian.Uint16(body[0:2]))
		topic := string(body[2 : 2+topicLen])
		offset := 2 + topicLen
		var pktID uint16
		if qos == 1 {
			pktID = binary.BigEndian.Uint16(body[offset : offset+2])
			offset += 2
		}
		payload := string(body[offset:])

		mu.Lock()
		gotTopic = topic
		gotBody = payload
		mu.Unlock()

		if qos == 1 {
			ack := []byte{pktTypePubAck << 4, 0x02, byte(pktID >> 8), byte(pktID)}
			_, _ = conn.Write(ack)
		}

		// Read DISCONNECT
		_, _, _, _ = readPacket(r)
	}()

	client, err := NewClient(Config{
		Broker:     "https://" + ln.Addr().String(),
		Topic:      "softrains/detections",
		ClientID:   "test-client",
		QoS:        1,
		ServerName: serverName,
		CACert:     caFile,
		Timeout:    3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect over TLS failed: %v", err)
	}

	wantPayload := `{"camera_ip":"192.168.68.114","detection_count":1}`
	if err := client.Publish(context.Background(), "softrains/detections", []byte(wantPayload)); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	_ = client.Close()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if gotTopic != "softrains/detections" {
		t.Errorf("broker got topic %q, want softrains/detections", gotTopic)
	}
	if gotBody != wantPayload {
		t.Errorf("broker got payload %q, want %q", gotBody, wantPayload)
	}
}

func TestClientRejectsPlaintextBroker(t *testing.T) {
	// Plain TCP listener that speaks plaintext instead of TLS.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 64)
		_, _ = conn.Read(buf)
		// Reply with plaintext MQTT CONNACK bytes instead of TLS ServerHello.
		_, _ = conn.Write([]byte{0x20, 0x02, 0x00, 0x00})
	}()

	_, caFile := generateTestCert(t, "cam2hub.local")
	client, err := NewClient(Config{
		Broker:     "https://" + ln.Addr().String(),
		Topic:      "softrains/detections",
		ServerName: "cam2hub.local",
		CACert:     caFile,
		Timeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	err = client.Connect(context.Background())
	if err == nil {
		t.Fatal("expected TLS error when connecting to plaintext broker, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "tls") {
		t.Errorf("expected TLS error message, got %q", err.Error())
	}
}
