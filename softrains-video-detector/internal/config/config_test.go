package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	aiclient "softrains-detector-ai-client"
)

func TestConfigDefaultsAndMQTTCertSharing(t *testing.T) {
	cfg := Config{
		RequireValidPose:           true,
		MinPoseConfidence:          50,
		RediscoveryIntervalMinutes: 15,
		MQTT: MQTTConfig{
			Enabled:    true,
			Broker:     "https://cam2hub.local:1884",
			ServerName: "cam2hub.local",
		},
		AI: aiclient.Config{
			Endpoint:   "192.168.68.103:9443",
			ServerName: "softrainsvision-analytics.local",
			CACert:     "/certs/ca.pem",
			ClientCert: "/certs/client.crt",
			ClientKey:  "/certs/client.key",
		},
	}
	cfg.ApplyDefaults()

	if cfg.PollInterval() != time.Second {
		t.Errorf("got PollInterval %v, want 1s", cfg.PollInterval())
	}
	if cfg.RediscoveryInterval() != 15*time.Minute {
		t.Errorf("got RediscoveryInterval %v, want 15m", cfg.RediscoveryInterval())
	}
	if cfg.MinPoseConfidence != 0.5 {
		t.Errorf("got MinPoseConfidence %v, want 0.5", cfg.MinPoseConfidence)
	}
	if !cfg.AI.IncludePose {
		t.Errorf("expected AI.IncludePose forced true when RequireValidPose=true")
	}
	if cfg.Viewer.EffectiveDetectionHold() != 60*time.Minute {
		t.Errorf("got EffectiveDetectionHold %v, want 60m", cfg.Viewer.EffectiveDetectionHold())
	}

	mcfg := cfg.MQTTClientConfig()
	if mcfg.CACert != "/certs/ca.pem" || mcfg.ClientCert != "/certs/client.crt" || mcfg.ClientKey != "/certs/client.key" {
		t.Errorf("expected MQTT to share RPC certs, got %+v", mcfg)
	}
	if mcfg.ServerName != "cam2hub.local" {
		t.Errorf("got MQTT ServerName %q, want cam2hub.local", mcfg.ServerName)
	}

	// Omitting mqtt.serverName must NOT fall back to ai.serverName.
	cfg.MQTT.ServerName = ""
	if got := cfg.MQTTClientConfig().ServerName; got != "" {
		t.Errorf("expected empty MQTT ServerName so broker host is used, got %q", got)
	}
}

func TestLoadCamerasFileBothFormats(t *testing.T) {
	dir := t.TempDir()

	scanResultJSON := `{"cidr":"192.168.68.0/24","cameras":[{"ip":"192.168.68.55","active":true,"capture_mode":"direct_http"}]}`
	p1 := filepath.Join(dir, "scan.json")
	if err := os.WriteFile(p1, []byte(scanResultJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cams1, err := LoadCamerasFile(p1)
	if err != nil || len(cams1) != 1 || cams1[0].IP != "192.168.68.55" {
		t.Fatalf("ScanResult format failed: cams=%+v err=%v", cams1, err)
	}

	arrayJSON := `[{"ip":"192.168.68.114","active":true,"capture_mode":"direct_http"}]`
	p2 := filepath.Join(dir, "array.json")
	if err := os.WriteFile(p2, []byte(arrayJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cams2, err := LoadCamerasFile(p2)
	if err != nil || len(cams2) != 1 || cams2[0].IP != "192.168.68.114" {
		t.Fatalf("array format failed: cams=%+v err=%v", cams2, err)
	}
}
