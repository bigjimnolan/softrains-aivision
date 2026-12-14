package discovery

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NewCaptureHTTPClient creates an HTTP client suitable for LAN camera snapshot polling
// (tolerates camera self-signed certificates and uses bounded timeouts).
func NewCaptureHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
		},
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}

// FormatSnapshotFilename returns "<ipaddr>_<macaddress>.jpg" using only letters and digits
// around the underscore separator.
func FormatSnapshotFilename(ip, mac string) string {
	return formatSnapshotFilename(ip, mac)
}

// CaptureCameraJPEG grabs a single verified JPEG frame from a discovered Camera.
// It prefers cam.CaptureMode ("direct_http" vs "rtsp") and falls back to the alternate transport if needed.
func CaptureCameraJPEG(ctx context.Context, client *http.Client, cam Camera, store *CredentialStore, timeout time.Duration, ffmpegPath string) (jpegBytes []byte, method string, err error) {
	if timeout <= 0 {
		timeout = defaultCaptureTimeout
	}
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if client == nil {
		httpTimeout := timeout
		if httpTimeout > 3*time.Second {
			httpTimeout = 3 * time.Second
		}
		client = NewCaptureHTTPClient(httpTimeout)
	}

	creds := store.CredentialsFor(cam)
	extraSnapURLs, extraRTSPPaths := store.HostOverrides(cam.IP)

	tryDirect := func() ([]byte, error) {
		var urls []string
		add := func(u string) {
			if u != "" && (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) {
				urls = appendUnique(urls, u)
			}
		}
		if cam.Capture != nil && cam.Capture.Method == "direct_http" {
			add(cam.Capture.URL)
		}
		for _, u := range buildCandidateSnapshotURLs(cam, extraSnapURLs) {
			add(u)
		}
		if len(urls) == 0 {
			return nil, fmt.Errorf("no direct HTTP snapshot URL available")
		}

		var lastErr error
		for _, rawURL := range urls {
			for _, cred := range creds {
				if data, ok, err := fetchDirectJPEG(ctx, client, rawURL, cred); ok {
					return data, nil
				} else if err != nil {
					lastErr = err
				}
			}
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("direct HTTP snapshot failed")
		}
		return nil, lastErr
	}

	tryRTSP := func() ([]byte, error) {
		var urls []string
		add := func(u string) {
			if u != "" && strings.HasPrefix(u, "rtsp://") {
				urls = appendUnique(urls, u)
			}
		}
		if cam.Capture != nil && cam.Capture.Method == "rtsp" {
			add(cam.Capture.URL)
		}
		for _, u := range buildCandidateCaptureRTSPURLs(cam, extraRTSPPaths) {
			add(u)
		}
		if len(urls) == 0 {
			return nil, fmt.Errorf("no RTSP stream URL available")
		}

		var lastErr error
		for _, rawURL := range urls {
			for _, cred := range creds {
				authURL := withURLCredentials(rawURL, cred)
				data, stderrStr, runErr := grabRTSPFrameFFmpeg(ctx, ffmpegPath, authURL, timeout)
				if runErr != nil {
					if stderrStr != "" {
						lastErr = fmt.Errorf("%s", strings.TrimSpace(stderrStr))
					} else {
						lastErr = runErr
					}
					continue
				}
				if _, _, ok := validateJPEG(data); ok {
					return data, nil
				}
				lastErr = fmt.Errorf("ffmpeg produced invalid JPEG")
			}
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("RTSP snapshot failed")
		}
		return nil, lastErr
	}

	if cam.CaptureMode == "rtsp" {
		if data, rErr := tryRTSP(); rErr == nil {
			return data, "rtsp", nil
		} else {
			if data2, dErr := tryDirect(); dErr == nil {
				return data2, "direct_http", nil
			}
			return nil, "", rErr
		}
	}

	if data, dErr := tryDirect(); dErr == nil {
		return data, "direct_http", nil
	} else {
		if data2, rErr := tryRTSP(); rErr == nil {
			return data2, "rtsp", nil
		}
		return nil, "", dErr
	}
}

func fetchDirectJPEG(ctx context.Context, client *http.Client, rawURL string, cred Credential) ([]byte, bool, error) {
	status, contentType, data, err := httpGetWithAuth(ctx, client, rawURL, cred, maxJPEGBytes)
	if err == nil && status == http.StatusOK {
		if _, _, ok := validateJPEG(data); ok {
			return data, true, nil
		}
	}

	// Some ONVIF cameras (e.g. ONVIF_ICAMERA gSOAP) authenticate snapshot.cgi via query parameters
	// (?username=...&password=...), which were stripped when persisting cameras JSON. Re-attach on demand.
	if cred.Password != "" {
		if u, parseErr := url.Parse(rawURL); parseErr == nil {
			q := u.Query()
			if q.Get("password") == "" && (q.Get("username") != "" || strings.Contains(u.Path, "snapshot.cgi")) {
				if q.Get("username") == "" && cred.Username != "" {
					q.Set("username", cred.Username)
				}
				q.Set("password", cred.Password)
				u.RawQuery = q.Encode()
				qStatus, _, qData, qErr := httpGetWithAuth(ctx, client, u.String(), cred, maxJPEGBytes)
				if qErr == nil && qStatus == http.StatusOK {
					if _, _, ok := validateJPEG(qData); ok {
						return qData, true, nil
					}
				}
			}
		}
	}

	if err != nil {
		return nil, false, err
	}
	if status != http.StatusOK {
		return nil, false, fmt.Errorf("HTTP %d", status)
	}
	return nil, false, fmt.Errorf("non-JPEG response (%s)", contentType)
}
