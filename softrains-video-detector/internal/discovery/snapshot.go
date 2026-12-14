package discovery

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"image/jpeg"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxJPEGBytes          = 15 * 1024 * 1024 // 15 MiB safety cap
	defaultCaptureTimeout = 8 * time.Second
	defaultCaptureWorkers = 8
)

// probeCamerasStreamsAndCapture concurrently detects enabled streams/channels/subtypes
// and attempts a JPEG screengrab (direct HTTP first, then RTSP fallback) for each camera.
func probeCamerasStreamsAndCapture(ctx context.Context, cameras []Camera, opts Options) {
	if len(cameras) == 0 || (!opts.ProbeStreams && !opts.ProbeCapture) {
		return
	}

	captureTimeout := opts.CaptureTimeout
	if captureTimeout <= 0 {
		captureTimeout = defaultCaptureTimeout
	}
	ffmpegPath := opts.FFmpegPath
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}

	if opts.SaveDir != "" {
		_ = os.MkdirAll(opts.SaveDir, 0o755)
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: opts.Timeout}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	httpTimeout := captureTimeout
	if httpTimeout > 3*time.Second {
		httpTimeout = 3 * time.Second
	}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   httpTimeout,
	}

	workers := defaultCaptureWorkers
	if len(cameras) < workers {
		workers = len(cameras)
	}

	jobs := make(chan int, len(cameras))
	for i := range cameras {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				probeSingleCameraMedia(ctx, &cameras[idx], httpClient, opts, captureTimeout, ffmpegPath)
			}
		}()
	}
	wg.Wait()
}

func probeSingleCameraMedia(ctx context.Context, cam *Camera, client *http.Client, opts Options, captureTimeout time.Duration, ffmpegPath string) {
	creds := opts.Credentials.CredentialsFor(*cam)
	extraSnapURLs, extraRTSPPaths := opts.Credentials.HostOverrides(cam.IP)

	// Step 1: Enumerate enabled channels, subtypes, ONVIF profiles, and snapshot URIs.
	if opts.ProbeStreams {
		streams := detectCameraStreams(ctx, cam, client, creds, extraRTSPPaths, opts.Timeout)
		if len(streams) > 0 {
			cam.Streams = streams
		}
	}

	if !opts.ProbeCapture {
		return
	}

	// Step 2: Try direct HTTP/HTTPS JPEG snapshot first.
	directURLs := buildCandidateSnapshotURLs(*cam, extraSnapURLs)
	var lastErr string
	sawAuthError := false

	if len(directURLs) > 0 {
		info, authErr, errMsg := tryDirectHTTPSnapshot(ctx, client, directURLs, creds, opts.SaveDir, cam.IP, cam.MAC)
		if info != nil {
			cam.Active = true
			cam.CaptureMode = "direct_http"
			cam.Capture = info
			return
		}
		if authErr {
			sawAuthError = true
		}
		if errMsg != "" {
			lastErr = errMsg
		}
	}

	// Step 3: Fallback to RTSP JPEG frame grab via ffmpeg.
	if cam.RTSP != nil || len(cam.Streams) > 0 || len(extraRTSPPaths) > 0 {
		rtspURLs := buildCandidateCaptureRTSPURLs(*cam, extraRTSPPaths)
		if len(rtspURLs) > 0 {
			info, authErr, errMsg := tryRTSPSnapshot(ctx, ffmpegPath, rtspURLs, creds, len(cam.Streams) > 0, opts.Timeout, captureTimeout, opts.SaveDir, cam.IP, cam.MAC)
			if info != nil {
				cam.Active = true
				cam.CaptureMode = "rtsp"
				cam.Capture = info
				return
			}
			if authErr {
				sawAuthError = true
			}
			if errMsg != "" {
				lastErr = errMsg
			}
		}
	}

	cam.Active = false
	cam.CaptureMode = "none"
	if sawAuthError {
		lastErr = "authentication required (provide credentials via -creds or -user/-pass)"
	} else if lastErr == "" {
		lastErr = "no reachable snapshot URL or RTSP stream"
	}
	cam.Capture = &CaptureInfo{
		Method: "none",
		Error:  lastErr,
	}
}

func buildCandidateSnapshotURLs(cam Camera, extraSnapURLs []string) []string {
	var urls []string
	add := func(u string) {
		if u != "" {
			urls = appendUnique(urls, u)
		}
	}

	// 1. User-configured snapshot URLs for this host.
	for _, u := range extraSnapURLs {
		add(u)
	}

	// 2. Snapshot URLs discovered via ONVIF GetSnapshotUri or Amcrest CGI Encode config.
	// Prefer rawSnapshotURL when present (some ONVIF cameras require query-param auth returned by GetSnapshotUri).
	for _, s := range cam.Streams {
		if s.rawSnapshotURL != "" {
			add(s.rawSnapshotURL)
		} else {
			add(s.SnapshotURL)
		}
	}

	// Skip default HTTP guessing if no HTTP/HTTPS ports are open.
	if !hasAnyPort(cam.OpenPorts, 80, 443, 8080, 8000) {
		return urls
	}

	// Build scheme/port bases in preference order.
	var bases []string
	if hasPort(cam.OpenPorts, 80) {
		bases = append(bases, fmt.Sprintf("http://%s:80", cam.IP))
	}
	if hasPort(cam.OpenPorts, 443) {
		bases = append(bases, fmt.Sprintf("https://%s:443", cam.IP))
	}
	if hasPort(cam.OpenPorts, 8080) {
		bases = append(bases, fmt.Sprintf("http://%s:8080", cam.IP))
	}
	if hasPort(cam.OpenPorts, 8000) {
		bases = append(bases, fmt.Sprintf("http://%s:8000", cam.IP))
	}

	// 3. Amcrest/Dahua CGI snapshot paths.
	if isAmcrestOrDahua(cam) {
		for _, base := range bases {
			add(base + "/cgi-bin/snapshot.cgi?channel=1")
			add(base + "/cgi-bin/snapshot.cgi")
		}
		return urls
	}

	// Don't waste HTTP guesses on SOAP-only gSOAP servers unless explicitly listed above.
	if cam.HTTP != nil && strings.Contains(strings.ToLower(cam.HTTP.Server), "gsoap") {
		return urls
	}

	// 4. Generic camera snapshot paths for other HTTP-enabled devices.
	if len(bases) > 0 {
		primary := bases[0]
		add(primary + "/snapshot.jpg")
		add(primary + "/snap.jpg")
		add(primary + "/cgi-bin/snapshot.cgi")
		add(primary + "/image/jpeg.cgi")
	}

	return urls
}

func tryDirectHTTPSnapshot(ctx context.Context, client *http.Client, urls []string, creds []Credential, saveDir, ip, mac string) (*CaptureInfo, bool, string) {
	sawAuthErr := false
	var lastErr string

	for _, rawURL := range urls {
		if ctx.Err() != nil {
			break
		}
		for _, cred := range creds {
			status, contentType, data, err := httpGetWithAuth(ctx, client, rawURL, cred, maxJPEGBytes)
			if err != nil {
				lastErr = err.Error()
				break // connection/TLS error on this URL; move to next URL
			}
			if status == http.StatusUnauthorized {
				sawAuthErr = true
				lastErr = "HTTP 401 Unauthorized"
				continue // try next credential
			}
			if status != http.StatusOK {
				lastErr = fmt.Sprintf("HTTP %d", status)
				break // 404/403/500 on this path; try next URL
			}

			w, h, ok := validateJPEG(data)
			if !ok {
				lastErr = fmt.Sprintf("non-JPEG response (%s)", contentType)
				break
			}

			cleanURL := sanitizeURL(rawURL)
			savedPath := saveSnapshotIfRequested(saveDir, ip, mac, data)
			return &CaptureInfo{
				Method:      "direct_http",
				URL:         cleanURL,
				Command:     fmt.Sprintf("GET %s", cleanURL),
				ContentType: "image/jpeg",
				SizeBytes:   len(data),
				Width:       w,
				Height:      h,
				SavedPath:   savedPath,
			}, false, ""
		}
	}

	return nil, sawAuthErr, lastErr
}

func buildCandidateCaptureRTSPURLs(cam Camera, extraRTSPPaths []string) []string {
	var urls []string
	add := func(u string) {
		if u != "" {
			urls = appendUnique(urls, u)
		}
	}

	// Prefer already-verified enabled streams first (main stream / lowest subtype first).
	for _, s := range cam.Streams {
		if s.rawRTSPURL != "" {
			add(s.rawRTSPURL)
		} else if s.RTSPURL != "" {
			add(s.RTSPURL)
		}
	}

	port := 554
	if cam.RTSP != nil && cam.RTSP.Port != 0 {
		port = cam.RTSP.Port
	}
	hostPort := net.JoinHostPort(cam.IP, strconv.Itoa(port))

	for _, p := range extraRTSPPaths {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		add(fmt.Sprintf("rtsp://%s%s", hostPort, p))
	}

	if cam.RTSP != nil {
		for _, u := range cam.RTSP.SuggestedURLs {
			add(u)
		}
	}

	// Add vendor-specific fallback paths if we didn't get verified streams.
	if len(cam.Streams) == 0 {
		for _, p := range buildCandidateRTSPPaths(cam, nil) {
			add(fmt.Sprintf("rtsp://%s%s", hostPort, p))
		}
	}

	return urls
}

func tryRTSPSnapshot(ctx context.Context, ffmpegPath string, urls []string, creds []Credential, verifiedStreams bool, probeTimeout, captureTimeout time.Duration, saveDir, ip, mac string) (*CaptureInfo, bool, string) {
	if _, err := exec.LookPath(ffmpegPath); err != nil {
		return nil, false, fmt.Sprintf("ffmpeg not found (%s): %v", ffmpegPath, err)
	}

	sawAuthErr := false
	var lastErr string

	// Cap candidate attempts so an unreachable/auth-locked camera doesn't stall the scan.
	maxURLs := len(urls)
	if maxURLs > 4 {
		maxURLs = 4
	}

	for _, rawURL := range urls[:maxURLs] {
		if ctx.Err() != nil {
			break
		}
		cleanURL := sanitizeURL(rawURL)

		// When stream paths were not already verified via ProbeStreams, run a fast RTSP DESCRIBE
		// pre-check before spawning ffmpeg so 401/404 paths fail in milliseconds.
		if !verifiedStreams {
			preflightCreds, preAuthErr, preErr := preflightRTSPURL(ctx, rawURL, creds, probeTimeout)
			if len(preflightCreds) == 0 {
				if preAuthErr {
					sawAuthErr = true
					lastErr = "RTSP 401 Unauthorized"
					break // all credentials rejected on this host; no need to test more paths
				}
				if preErr != "" {
					lastErr = preErr
				}
				continue
			}
			creds = preflightCreds
		}

		allCreds401 := true
		for _, cred := range creds {
			authURL := withURLCredentials(rawURL, cred)
			data, stderrStr, err := grabRTSPFrameFFmpeg(ctx, ffmpegPath, authURL, captureTimeout)
			if err != nil {
				lowerErr := strings.ToLower(stderrStr + " " + err.Error())
				if strings.Contains(lowerErr, "401") || strings.Contains(lowerErr, "unauthorized") {
					sawAuthErr = true
					lastErr = "RTSP 401 Unauthorized"
					continue // try next credential
				}
				allCreds401 = false
				if stderrStr != "" {
					lastErr = strings.TrimSpace(stderrStr)
				} else {
					lastErr = err.Error()
				}
				break // path failed (e.g., 404 or timeout); try next URL
			}

			allCreds401 = false
			w, h, ok := validateJPEG(data)
			if !ok {
				lastErr = "ffmpeg produced invalid JPEG output"
				break
			}

			savedPath := saveSnapshotIfRequested(saveDir, ip, mac, data)
			return &CaptureInfo{
				Method:      "rtsp",
				URL:         cleanURL,
				Command:     fmt.Sprintf("ffmpeg -rtsp_transport tcp -i %q -frames:v 1 -q:v 2 -f image2pipe -vcodec mjpeg -", cleanURL),
				ContentType: "image/jpeg",
				SizeBytes:   len(data),
				Width:       w,
				Height:      h,
				SavedPath:   savedPath,
			}, false, ""
		}
		if allCreds401 && sawAuthErr {
			break
		}
	}

	return nil, sawAuthErr, lastErr
}

// preflightRTSPURL quickly tests RTSP DESCRIBE to filter out 401/404 paths before launching ffmpeg.
func preflightRTSPURL(ctx context.Context, cleanURL string, creds []Credential, timeout time.Duration) (usable []Credential, authErr bool, errMsg string) {
	u, err := parseRTSPHostPortPath(cleanURL)
	if err != nil {
		return creds, false, ""
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	for _, cred := range creds {
		code, _, dErr := rtspDescribeWithAuth(ctx, u.host, u.port, u.path, cred, timeout)
		if dErr != nil {
			return nil, false, dErr.Error()
		}
		if code == 401 {
			authErr = true
			errMsg = "RTSP 401 Unauthorized"
			continue
		}
		if code == 404 || code == 400 || code == 454 {
			return nil, false, fmt.Sprintf("RTSP %d for %s", code, u.path)
		}
		// 200 OK or unusual non-401/404 status (e.g., 405/501): let ffmpeg attempt it with this cred.
		return []Credential{cred}, false, ""
	}
	return nil, authErr, errMsg
}

type rtspParts struct {
	host string
	port int
	path string
}

func parseRTSPHostPortPath(rawURL string) (rtspParts, error) {
	rest := strings.TrimPrefix(rawURL, "rtsp://")
	slashIdx := strings.Index(rest, "/")
	hostPort := rest
	path := "/"
	if slashIdx >= 0 {
		hostPort = rest[:slashIdx]
		path = rest[slashIdx:]
	}
	if atIdx := strings.LastIndex(hostPort, "@"); atIdx >= 0 {
		hostPort = hostPort[atIdx+1:]
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return rtspParts{host: hostPort, port: 554, path: path}, nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		port = 554
	}
	return rtspParts{host: host, port: port, path: path}, nil
}

func grabRTSPFrameFFmpeg(ctx context.Context, ffmpegPath, authURL string, timeout time.Duration) ([]byte, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	timeoutMicros := strconv.FormatInt(timeout.Microseconds(), 10)
	cmd := exec.CommandContext(runCtx, ffmpegPath,
		"-nostdin",
		"-loglevel", "error",
		"-rtsp_transport", "tcp",
		"-timeout", timeoutMicros,
		"-i", authURL,
		"-frames:v", "1",
		"-q:v", "2",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-",
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		// Sanitize any credentials that ffmpeg might echo in stderr.
		cleanStderr := redactCredentialsFromText(stderr.String(), authURL)
		return nil, cleanStderr, err
	}
	return stdout.Bytes(), "", nil
}

func redactCredentialsFromText(text, authURL string) string {
	clean := sanitizeURL(authURL)
	if authURL != clean {
		text = strings.ReplaceAll(text, authURL, clean)
	}
	return text
}

// validateJPEG verifies JPEG magic bytes (FF D8 FF) and decodes its header to confirm dimensions.
func validateJPEG(data []byte) (width, height int, ok bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return 0, 0, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func saveSnapshotIfRequested(saveDir, ip, mac string, data []byte) string {
	if saveDir == "" || len(data) == 0 {
		return ""
	}
	filename := formatSnapshotFilename(ip, mac)
	fullPath := filepath.Join(saveDir, filename)
	if err := os.WriteFile(fullPath, data, 0o644); err != nil {
		return ""
	}
	return fullPath
}

// formatSnapshotFilename produces "<ipaddr>_<macaddress>.jpg" containing only letters and digits
// around the separator underscore (e.g., "1921686855_a0603205e0b8.jpg").
func formatSnapshotFilename(ip, mac string) string {
	cleanIP := keepAlphaNum(ip)
	if cleanIP == "" {
		cleanIP = "unknownip"
	}
	cleanMAC := strings.ToLower(keepAlphaNum(mac))
	if cleanMAC == "" {
		cleanMAC = "unknownmac"
	}
	return cleanIP + "_" + cleanMAC + ".jpg"
}

func keepAlphaNum(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
