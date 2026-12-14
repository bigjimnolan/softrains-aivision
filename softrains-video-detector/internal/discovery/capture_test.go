package discovery

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 180, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestDirectHTTPSnapshotWithDigestAuth(t *testing.T) {
	jpegBytes := makeTestJPEG(t, 64, 48)
	authAttempts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "" {
			w.Header().Set("WWW-Authenticate", `Digest realm="Login to AMC123", qop="auth", nonce="abcdef123456", opaque="001122"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authAttempts++
		if !strings.HasPrefix(auth, "Digest ") || !strings.Contains(auth, `username="admin"`) || !strings.Contains(auth, `realm="Login to AMC123"`) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	defer srv.Close()

	saveDir := t.TempDir()
	creds := []Credential{{Username: "admin", Password: "secret"}}
	info, authErr, errMsg := tryDirectHTTPSnapshot(context.Background(), srv.Client(), []string{srv.URL + "/cgi-bin/snapshot.cgi?channel=1"}, creds, saveDir, "192.168.68.55", "A0:60:32:05:E0:B8")
	if info == nil {
		t.Fatalf("expected capture info, got authErr=%v errMsg=%q", authErr, errMsg)
	}
	if authAttempts != 1 {
		t.Errorf("got %d digest auth attempts, want 1", authAttempts)
	}
	if info.Method != "direct_http" {
		t.Errorf("got method %q, want direct_http", info.Method)
	}
	if info.Width != 64 || info.Height != 48 {
		t.Errorf("got dimensions %dx%d, want 64x48", info.Width, info.Height)
	}
	if info.SavedPath != filepath.Join(saveDir, "1921686855_a0603205e0b8.jpg") {
		t.Errorf("unexpected saved path %q", info.SavedPath)
	}
	if _, err := os.Stat(info.SavedPath); err != nil {
		t.Errorf("expected saved jpeg on disk: %v", err)
	}
}

func TestFormatSnapshotFilename(t *testing.T) {
	if got := formatSnapshotFilename("192.168.68.114", "F0:00:05:1E:A3:43"); got != "19216868114_f000051ea343.jpg" {
		t.Errorf("got %q, want 19216868114_f000051ea343.jpg", got)
	}
	if got := formatSnapshotFilename("192.168.68.114", ""); got != "19216868114_unknownmac.jpg" {
		t.Errorf("got %q, want 19216868114_unknownmac.jpg", got)
	}
}

func TestParseAmcrestEncodeConfig(t *testing.T) {
	sample := `table.Encode[0].MainFormat[0].VideoEnable=true
table.Encode[0].MainFormat[0].Video.Compression=H.265
table.Encode[0].MainFormat[0].Video.Width=2592
table.Encode[0].MainFormat[0].Video.Height=1944
table.Encode[0].MainFormat[0].Video.FPS=20
table.Encode[0].ExtraFormat[0].VideoEnable=true
table.Encode[0].ExtraFormat[0].Video.Compression=H.264
table.Encode[0].ExtraFormat[0].Video.Width=704
table.Encode[0].ExtraFormat[0].Video.Height=480
table.Encode[0].ExtraFormat[0].Video.FPS=15
table.Encode[0].ExtraFormat[1].VideoEnable=false
table.Encode[0].ExtraFormat[1].Video.Compression=H.264
`
	profiles := parseAmcrestEncodeConfig(sample, "192.168.68.55", 554, "http://192.168.68.55:80")
	if len(profiles) != 2 {
		t.Fatalf("got %d profiles, want 2: %+v", len(profiles), profiles)
	}
	if profiles[0].Channel != 1 || profiles[0].Subtype == nil || *profiles[0].Subtype != 0 {
		t.Errorf("unexpected main profile channel/subtype: %+v", profiles[0])
	}
	if profiles[0].Resolution != "2592x1944" || profiles[0].Codec != "H.265" || profiles[0].FPS != 20 {
		t.Errorf("unexpected main profile metadata: %+v", profiles[0])
	}
	if profiles[1].Channel != 1 || profiles[1].Subtype == nil || *profiles[1].Subtype != 1 {
		t.Errorf("unexpected sub profile channel/subtype: %+v", profiles[1])
	}
	if profiles[1].Resolution != "704x480" || profiles[1].Codec != "H.264" {
		t.Errorf("unexpected sub profile metadata: %+v", profiles[1])
	}
}

func TestParseONVIFProfilesXML(t *testing.T) {
	sample := `<?xml version="1.0" encoding="UTF-8"?>
<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope"
  xmlns:trt="http://www.onvif.org/ver10/media/wsdl"
  xmlns:tt="http://www.onvif.org/ver10/schema">
  <SOAP-ENV:Body>
    <trt:GetProfilesResponse>
      <trt:Profiles token="MediaProfile000" fixed="true">
        <tt:Name>MediaProfile_Channel1_MainStream</tt:Name>
        <tt:VideoEncoderConfiguration token="VideoEnc000">
          <tt:Name>VideoEnc000</tt:Name>
          <tt:Encoding>H264</tt:Encoding>
          <tt:Resolution><tt:Width>1920</tt:Width><tt:Height>1080</tt:Height></tt:Resolution>
          <tt:RateControl><tt:FrameRateLimit>30</tt:FrameRateLimit></tt:RateControl>
        </tt:VideoEncoderConfiguration>
      </trt:Profiles>
      <trt:Profiles token="MediaProfile001" fixed="true">
        <tt:Name>MediaProfile_Channel1_SubStream1</tt:Name>
        <tt:VideoEncoderConfiguration token="VideoEnc001">
          <tt:Encoding>H264</tt:Encoding>
          <tt:Resolution><tt:Width>640</tt:Width><tt:Height>480</tt:Height></tt:Resolution>
          <tt:RateControl><tt:FrameRateLimit>15</tt:FrameRateLimit></tt:RateControl>
        </tt:VideoEncoderConfiguration>
      </trt:Profiles>
    </trt:GetProfilesResponse>
  </SOAP-ENV:Body>
</SOAP-ENV:Envelope>`

	profiles := parseONVIFProfilesXML([]byte(sample))
	if len(profiles) != 2 {
		t.Fatalf("got %d profiles, want 2", len(profiles))
	}
	if profiles[0].token != "MediaProfile000" || profiles[0].name != "MediaProfile_Channel1_MainStream" || profiles[0].resolution != "1920x1080" || profiles[0].fps != 30 {
		t.Errorf("unexpected profile 0: %+v", profiles[0])
	}
	if profiles[1].token != "MediaProfile001" || profiles[1].resolution != "640x480" || profiles[1].fps != 15 {
		t.Errorf("unexpected profile 1: %+v", profiles[1])
	}
}

func TestParseSDPInfo(t *testing.T) {
	sdp := "v=0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=framesize:96 1920-1080\r\nm=audio 0 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\n"
	codec, res := parseSDPInfo(sdp)
	if codec != "H264" || res != "1920x1080" {
		t.Errorf("got (%q, %q), want (H264, 1920x1080)", codec, res)
	}
}

func TestCredentialPrecedenceAndSanitization(t *testing.T) {
	store := &CredentialStore{
		Default: &Credential{Username: "defaultUser", Password: "p1"},
		Vendors: map[string]Credential{
			"amcrest": {Username: "amcrestUser", Password: "p2"},
		},
		Hosts: map[string]Credential{
			"192.168.68.55": {Username: "hostUser", Password: "p3"},
		},
	}

	creds := store.CredentialsFor(Camera{IP: "192.168.68.55", Vendor: "Amcrest"})
	if len(creds) != 4 {
		t.Fatalf("got %d credentials, want 4", len(creds))
	}
	if creds[0].Username != "hostUser" || creds[1].Username != "amcrestUser" || creds[2].Username != "defaultUser" || creds[3].Username != "" {
		t.Errorf("unexpected credential order: %+v", creds)
	}

	authURL := withURLCredentials("rtsp://192.168.68.55:554/cam/realmonitor?channel=1&subtype=0", creds[0])
	if !strings.Contains(authURL, "hostUser:p3@") {
		t.Errorf("expected credentials in authURL, got %q", authURL)
	}
	clean := sanitizeURL(authURL)
	if strings.Contains(clean, "p3") || strings.Contains(clean, "hostUser") {
		t.Errorf("expected sanitized URL without credentials, got %q", clean)
	}
	redacted := redactCredentialsFromText("error opening "+authURL+": 401", authURL)
	if strings.Contains(redacted, "p3") {
		t.Errorf("expected password redacted from stderr, got %q", redacted)
	}

	querySecret := "http://192.168.68.114:80/cgi-bin/snapshot.cgi?stream=1&username=admin&password=supersecret"
	cleanQuery := sanitizeURL(querySecret)
	if strings.Contains(cleanQuery, "supersecret") || strings.Contains(cleanQuery, "password=") {
		t.Errorf("expected query password stripped, got %q", cleanQuery)
	}
	if !strings.Contains(cleanQuery, "stream=1") {
		t.Errorf("expected non-secret query params preserved, got %q", cleanQuery)
	}
}
