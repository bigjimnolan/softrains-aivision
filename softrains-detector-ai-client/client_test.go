package aiclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func generateTestCert(t *testing.T, serverName string) (tlsCert tls.Certificate, caFile string) {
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

	tlsCert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("x509 keypair: %v", err)
	}

	caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatalf("write ca: %v", err)
	}
	return tlsCert, caFile
}

func startMockAIServer(t *testing.T, cert tls.Certificate, responseJSON string) (addr string, closeFn func()) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				var hdr map[string]any
				if err := json.Unmarshal(line, &hdr); err != nil {
					return
				}
				if ps, ok := hdr["payload_size"].(float64); ok && int(ps) > 0 {
					if _, err := io.CopyN(io.Discard, r, int64(ps)); err != nil {
						return
					}
				}
				_, _ = io.WriteString(c, responseJSON+"\n")
			}(conn)
		}
	}()

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestClientDetectImageAndJPEG(t *testing.T) {
	const serverName = "softrainsvision-analytics.local"
	cert, caFile := generateTestCert(t, serverName)

	respPayload := `{"schema":"softrains-rpc-v1","service":"pose","command":"detect_humans","request_id":"req-1","success":true,"result":{"detections":[{"class_id":0,"confidence":0.92,"x":0.1,"y":0.2,"width":0.3,"height":0.5,"pose":{"left_wrist":{"x":0.5,"y":0.4,"confidence":0.85}}},{"class_id":0,"confidence":0.2,"x":0.1,"y":0.2,"width":0.3,"height":0.5}],"count":2,"pose_enabled":true,"pose_requested":true}}`
	addr, stop := startMockAIServer(t, cert, respPayload)
	defer stop()

	client, err := NewClient(Config{
		Endpoint:            addr,
		ServerName:          serverName,
		CACert:              caFile,
		Timeout:             3 * time.Second,
		IncludePose:         true,
		ConfidenceThreshold: 0.5,
		MinBoxWidth:         10,
		MinBoxHeight:        20,
		MinBoxArea:          200,
		MaxAreaRatio:        0.9,
		MaxWidthRatio:       0.95,
		MaxHeightRatio:      0.95,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 100, G: 150, B: 200, A: 255})
		}
	}

	dets, rawResp, err := client.DetectImage(context.Background(), img, "req-1")
	if err != nil {
		t.Fatalf("DetectImage: %v", err)
	}
	if rawResp.Count != 2 {
		t.Errorf("got raw count %d, want 2", rawResp.Count)
	}
	if len(dets) != 1 {
		t.Fatalf("got %d filtered detections, want 1", len(dets))
	}
	if dets[0].BoundingBox != image.Rect(64, 96, 256, 336) {
		t.Errorf("got box %v, want (64,96)-(256,336)", dets[0].BoundingBox)
	}
	if lw, ok := dets[0].Pose[PoseKeyLeftWrist]; !ok || lw.Confidence != 0.85 {
		t.Errorf("unexpected left_wrist pose: %+v", dets[0].Pose)
	}

	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	jpegDets, _, err := client.DetectJPEG(context.Background(), jpegBuf.Bytes(), "req-2")
	if err != nil {
		t.Fatalf("DetectJPEG: %v", err)
	}
	if len(jpegDets) != 1 {
		t.Fatalf("got %d detections from JPEG, want 1", len(jpegDets))
	}
}

func TestNormalizeLegacyResponse(t *testing.T) {
	legacy := []byte(`{"detections":[],"count":0}`)
	env, err := NormalizeResponse(legacy, "pose", "detect_humans", "abc")
	if err != nil {
		t.Fatalf("NormalizeResponse: %v", err)
	}
	if !env.Success || env.Service != "pose" || env.Command != "detect_humans" || env.RequestID != "abc" {
		t.Errorf("unexpected normalized envelope: %+v", env)
	}
}
