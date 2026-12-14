package discovery

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	sdpRtpmapRe     = regexp.MustCompile(`(?i)a=rtpmap:\d+\s+([A-Z0-9_-]+)/\d+`)
	sdpFramesizeRe  = regexp.MustCompile(`(?i)a=(?:framesize:\d+\s+(\d+)-(\d+)|x-dimensions:(\d+),(\d+))`)
	amcrestEncodeRe = regexp.MustCompile(`^table\.Encode\[(\d+)\]\.(MainFormat|ExtraFormat)\[(\d+)\]\.([^=]+)=(.*)$`)
)

// detectCameraStreams enumerates enabled channels, subtypes, and stream profiles using:
// 1) ONVIF GetProfiles/GetStreamUri/GetSnapshotUri (if ONVIF is present),
// 2) Amcrest/Dahua CGI Encode config (if Amcrest/Dahua HTTP CGI is accessible), and
// 3) RTSP DESCRIBE probing across vendor-appropriate channels/subtypes/paths.
func detectCameraStreams(ctx context.Context, cam *Camera, client *http.Client, creds []Credential, rtspPaths []string, timeout time.Duration) []StreamProfile {
	var profiles []StreamProfile
	seenURLs := make(map[string]int) // sanitized RTSP URL -> index in profiles

	addOrMerge := func(p StreamProfile) {
		key := sanitizeURL(p.RTSPURL)
		if key == "" {
			key = sanitizeURL(p.SnapshotURL)
		}
		if key == "" {
			return
		}
		if idx, exists := seenURLs[key]; exists {
			existing := &profiles[idx]
			if existing.Name == "" {
				existing.Name = p.Name
			}
			if existing.Channel == 0 {
				existing.Channel = p.Channel
			}
			if existing.Subtype == nil {
				existing.Subtype = p.Subtype
			}
			if existing.SnapshotURL == "" {
				existing.SnapshotURL = p.SnapshotURL
			}
			if existing.rawSnapshotURL == "" {
				existing.rawSnapshotURL = p.rawSnapshotURL
			}
			if existing.rawRTSPURL == "" {
				existing.rawRTSPURL = p.rawRTSPURL
			}
			if existing.Codec == "" {
				existing.Codec = p.Codec
			}
			if existing.Resolution == "" {
				existing.Resolution = p.Resolution
			}
			if existing.FPS == 0 {
				existing.FPS = p.FPS
			}
			return
		}
		seenURLs[key] = len(profiles)
		profiles = append(profiles, p)
	}

	// 1. ONVIF Media GetProfiles -> GetStreamUri + GetSnapshotUri.
	// Use WS-Discovery XAddrs when present, or fall back to direct /onvif/device_service on HTTP/gSOAP cameras.
	onvifXAddrs := candidateONVIFXAddrs(*cam)
	if len(onvifXAddrs) > 0 {
		for _, cred := range creds {
			onvifProfiles, err := queryONVIFProfiles(ctx, client, onvifXAddrs, cred)
			if err == nil && len(onvifProfiles) > 0 {
				if cam.ONVIF == nil {
					cam.ONVIF = &ONVIFInfo{XAddrs: []string{onvifXAddrs[0]}}
					cam.DiscoveryMethods = appendUnique(cam.DiscoveryMethods, "onvif")
				}
				if devInfo, dErr := queryONVIFDeviceInfo(ctx, client, onvifXAddrs[0], cred); dErr == nil && devInfo != nil {
					if cam.Vendor == "" && devInfo.Manufacturer != "" {
						cam.Vendor = devInfo.Manufacturer
					}
					if cam.Model == "" && devInfo.Model != "" {
						cam.Model = devInfo.Model
					}
					if cam.Firmware == "" && devInfo.Firmware != "" {
						cam.Firmware = devInfo.Firmware
					}
					if cam.Serial == "" && devInfo.Serial != "" {
						cam.Serial = devInfo.Serial
					}
				}
				for _, p := range onvifProfiles {
					addOrMerge(p)
				}
				break
			}
		}
	}

	// 2. Amcrest/Dahua HTTP CGI Encode config (reveals all enabled channels & subtypes).
	if isAmcrestOrDahua(*cam) && hasAnyPort(cam.OpenPorts, 80, 443, 8080) {
		cgiProfiles := queryAmcrestEncodeConfig(ctx, client, *cam, creds)
		for _, p := range cgiProfiles {
			addOrMerge(p)
		}
	}

	// 3. RTSP DESCRIBE probing (covers Eufy, headless cameras, custom paths, and verifies channels/subtypes directly).
	if cam.RTSP != nil {
		rtspPort := cam.RTSP.Port
		if rtspPort == 0 {
			rtspPort = 554
		}
		probed := probeRTSPStreams(ctx, *cam, rtspPort, creds, rtspPaths, timeout)
		for _, p := range probed {
			addOrMerge(p)
		}
	}

	return profiles
}

// queryAmcrestEncodeConfig fetches /cgi-bin/configManager.cgi?action=getConfig&name=Encode
// and parses enabled channels and main/extra subtypes (subtype=0, 1, 2).
func queryAmcrestEncodeConfig(ctx context.Context, client *http.Client, cam Camera, creds []Credential) []StreamProfile {
	var baseURLs []string
	if hasPort(cam.OpenPorts, 80) {
		baseURLs = append(baseURLs, fmt.Sprintf("http://%s:80", cam.IP))
	}
	if hasPort(cam.OpenPorts, 443) {
		baseURLs = append(baseURLs, fmt.Sprintf("https://%s:443", cam.IP))
	}
	if hasPort(cam.OpenPorts, 8080) {
		baseURLs = append(baseURLs, fmt.Sprintf("http://%s:8080", cam.IP))
	}

	rtspPort := 554
	if cam.RTSP != nil && cam.RTSP.Port != 0 {
		rtspPort = cam.RTSP.Port
	}

	for _, base := range baseURLs {
		cfgURL := base + "/cgi-bin/configManager.cgi?action=getConfig&name=Encode"
		for _, cred := range creds {
			status, _, body, err := httpGetWithAuth(ctx, client, cfgURL, cred, 256*1024)
			if err != nil {
				break // connection error on this scheme/port, try next base URL
			}
			if status == http.StatusOK && strings.Contains(string(body), "table.Encode[") {
				return parseAmcrestEncodeConfig(string(body), cam.IP, rtspPort, base)
			}
			if status != http.StatusUnauthorized {
				break
			}
		}
	}
	return nil
}

type encodeEntry struct {
	channel     int
	subtype     int
	enabled     bool
	compression string
	width       int
	height      int
	fps         int
}

func parseAmcrestEncodeConfig(body, ip string, rtspPort int, httpBase string) []StreamProfile {
	entries := make(map[string]*encodeEntry)
	getEntry := func(ch, sub int) *encodeEntry {
		k := fmt.Sprintf("%d:%d", ch, sub)
		if e, ok := entries[k]; ok {
			return e
		}
		e := &encodeEntry{channel: ch, subtype: sub}
		entries[k] = e
		return e
	}

	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		m := amcrestEncodeRe.FindStringSubmatch(line)
		if len(m) != 6 {
			continue
		}
		chIdx, _ := strconv.Atoi(m[1])
		formatKind := m[2]
		subIdx, _ := strconv.Atoi(m[3])
		field := m[4]
		val := strings.TrimSpace(m[5])

		// Amcrest MainFormat[0] is subtype=0; ExtraFormat[0] is subtype=1; ExtraFormat[1] is subtype=2.
		var subtype int
		if formatKind == "MainFormat" {
			if subIdx != 0 {
				continue
			}
			subtype = 0
		} else {
			subtype = subIdx + 1
		}

		e := getEntry(chIdx+1, subtype)
		switch field {
		case "VideoEnable":
			e.enabled = strings.EqualFold(val, "true")
		case "Video.Compression":
			e.compression = val
		case "Video.Width":
			e.width, _ = strconv.Atoi(val)
		case "Video.Height":
			e.height, _ = strconv.Atoi(val)
		case "Video.FPS":
			f, _ := strconv.ParseFloat(val, 64)
			e.fps = int(f)
		}
	}

	var keys []string
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var profiles []StreamProfile
	hostPort := net.JoinHostPort(ip, strconv.Itoa(rtspPort))
	for _, k := range keys {
		e := entries[k]
		if !e.enabled {
			continue
		}
		sub := e.subtype
		res := ""
		if e.width > 0 && e.height > 0 {
			res = fmt.Sprintf("%dx%d", e.width, e.height)
		}
		name := fmt.Sprintf("ch%d_main", e.channel)
		if sub > 0 {
			name = fmt.Sprintf("ch%d_sub%d", e.channel, sub)
		}
		profiles = append(profiles, StreamProfile{
			Name:        name,
			Channel:     e.channel,
			Subtype:     &sub,
			RTSPURL:     fmt.Sprintf("rtsp://%s/cam/realmonitor?channel=%d&subtype=%d", hostPort, e.channel, sub),
			SnapshotURL: fmt.Sprintf("%s/cgi-bin/snapshot.cgi?channel=%d", httpBase, e.channel),
			Codec:       e.compression,
			Resolution:  res,
			FPS:         e.fps,
			Source:      "amcrest_cgi",
		})
	}
	return profiles
}

// probeRTSPStreams sends authenticated RTSP DESCRIBE requests against candidate paths
// to determine which channels, subtypes, or stream paths are actively enabled.
func probeRTSPStreams(ctx context.Context, cam Camera, port int, creds []Credential, extraPaths []string, timeout time.Duration) []StreamProfile {
	candidatePaths := buildCandidateRTSPPaths(cam, extraPaths)
	hostPort := net.JoinHostPort(cam.IP, strconv.Itoa(port))

	// Find first credential that isn't rejected with 401 (or try each on the first candidate).
	workingCred := Credential{}
	credSelected := false

	var profiles []StreamProfile
	authFailedAll := false

	for _, path := range candidatePaths {
		if ctx.Err() != nil {
			break
		}

		var (
			status int
			sdp    string
			err    error
		)

		if credSelected {
			status, sdp, err = rtspDescribeWithAuth(ctx, cam.IP, port, path, workingCred, timeout)
		} else {
			for _, cred := range creds {
				status, sdp, err = rtspDescribeWithAuth(ctx, cam.IP, port, path, cred, timeout)
				if err != nil {
					break
				}
				if status != 401 {
					workingCred = cred
					credSelected = true
					break
				}
			}
			if !credSelected && status == 401 {
				authFailedAll = true
			}
		}

		if err != nil {
			break
		}
		if authFailedAll {
			// Don't spam 10 paths if none of our credentials authenticate against this camera.
			break
		}
		if status == 200 {
			codec, resolution := parseSDPInfo(sdp)
			rtspURL := fmt.Sprintf("rtsp://%s%s", hostPort, path)
			ch, sub := parseChannelSubtypeFromURL(rtspURL)
			profiles = append(profiles, StreamProfile{
				Channel:    ch,
				Subtype:    sub,
				RTSPURL:    rtspURL,
				Codec:      codec,
				Resolution: resolution,
				Source:     "rtsp_describe",
			})
		}
	}

	// For Amcrest/Dahua NVRs where channel=1 worked, also check channel=2..4 until one fails.
	if isAmcrestOrDahua(cam) && credSelected && len(profiles) > 0 {
		for ch := 2; ch <= 4; ch++ {
			if ctx.Err() != nil {
				break
			}
			foundOnChannel := false
			for sub := 0; sub <= 1; sub++ {
				path := fmt.Sprintf("/cam/realmonitor?channel=%d&subtype=%d", ch, sub)
				status, sdp, err := rtspDescribeWithAuth(ctx, cam.IP, port, path, workingCred, timeout)
				if err != nil {
					return profiles
				}
				if status == 200 {
					foundOnChannel = true
					codec, resolution := parseSDPInfo(sdp)
					subVal := sub
					profiles = append(profiles, StreamProfile{
						Channel:    ch,
						Subtype:    &subVal,
						RTSPURL:    fmt.Sprintf("rtsp://%s%s", hostPort, path),
						Codec:      codec,
						Resolution: resolution,
						Source:     "rtsp_describe",
					})
				}
			}
			if !foundOnChannel {
				break
			}
		}
	}

	return profiles
}

func buildCandidateRTSPPaths(cam Camera, extraPaths []string) []string {
	var paths []string
	add := func(p string) {
		if p == "" {
			return
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		paths = appendUnique(paths, p)
	}

	for _, p := range extraPaths {
		add(p)
	}

	switch {
	case isAmcrestOrDahua(cam):
		add("/cam/realmonitor?channel=1&subtype=0")
		add("/cam/realmonitor?channel=1&subtype=1")
		add("/cam/realmonitor?channel=1&subtype=2")
	case isEufyLike(cam):
		add("/live0")
		add("/live1")
		add("/stream0")
		add("/stream1")
		add("/")
	default:
		add("/live0")
		add("/live1")
		add("/stream0")
		add("/stream1")
		add("/stream2")
		add("/cam/realmonitor?channel=1&subtype=0")
		add("/cam/realmonitor?channel=1&subtype=1")
		add("/")
	}
	return paths
}

func candidateONVIFXAddrs(cam Camera) []string {
	if cam.ONVIF != nil && len(cam.ONVIF.XAddrs) > 0 {
		return cam.ONVIF.XAddrs
	}
	// Cameras serving gSOAP on HTTP (or RTSP cameras with HTTP open that didn't reply to multicast WS-Discovery)
	// commonly expose ONVIF at /onvif/device_service.
	var xaddrs []string
	isGSOAP := cam.HTTP != nil && strings.Contains(strings.ToLower(cam.HTTP.Server), "gsoap")
	if isGSOAP && cam.HTTP != nil {
		scheme := "http"
		if cam.HTTP.TLS {
			scheme = "https"
		}
		xaddrs = append(xaddrs, fmt.Sprintf("%s://%s:%d/onvif/device_service", scheme, cam.IP, cam.HTTP.Port))
		return xaddrs
	}
	if cam.RTSP != nil && hasPort(cam.OpenPorts, 80) {
		xaddrs = append(xaddrs, fmt.Sprintf("http://%s:80/onvif/device_service", cam.IP))
	}
	return xaddrs
}

func parseSDPInfo(sdp string) (codec string, resolution string) {
	if sdp == "" {
		return "", ""
	}
	inVideo := false
	for _, rawLine := range strings.Split(sdp, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "m=") {
			inVideo = strings.HasPrefix(line, "m=video")
			continue
		}
		if !inVideo {
			continue
		}
		if codec == "" {
			if m := sdpRtpmapRe.FindStringSubmatch(line); len(m) == 2 {
				codec = strings.ToUpper(m[1])
			}
		}
		if resolution == "" {
			if m := sdpFramesizeRe.FindStringSubmatch(line); len(m) == 5 {
				if m[1] != "" && m[2] != "" {
					resolution = m[1] + "x" + m[2]
				} else if m[3] != "" && m[4] != "" {
					resolution = m[3] + "x" + m[4]
				}
			}
		}
	}
	return codec, resolution
}

func parseChannelSubtypeFromURL(rawURL string) (channel int, subtype *int) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, nil
	}
	q := u.Query()
	if chStr := q.Get("channel"); chStr != "" {
		if ch, err := strconv.Atoi(chStr); err == nil {
			channel = ch
		}
	}
	if subStr := q.Get("subtype"); subStr != "" {
		if sub, err := strconv.Atoi(subStr); err == nil {
			subtype = &sub
		}
	}
	return channel, subtype
}

func isAmcrestOrDahua(cam Camera) bool {
	if cam.Dahua != nil {
		return true
	}
	v := strings.ToLower(cam.Vendor + " " + cam.MACVendor)
	if strings.Contains(v, "amcrest") || strings.Contains(v, "dahua") {
		return true
	}
	for _, m := range cam.DiscoveryMethods {
		if m == "dahua_tcp_37777" || m == "dahua_udp_37810" {
			return true
		}
	}
	return false
}

func isEufyLike(cam Camera) bool {
	v := strings.ToLower(cam.Vendor + " " + cam.MACVendor)
	return strings.Contains(v, "eufy") || strings.Contains(v, "anker")
}

func hasPort(ports []int, target int) bool {
	for _, p := range ports {
		if p == target {
			return true
		}
	}
	return false
}

func hasAnyPort(ports []int, targets ...int) bool {
	for _, t := range targets {
		if hasPort(ports, t) {
			return true
		}
	}
	return false
}
