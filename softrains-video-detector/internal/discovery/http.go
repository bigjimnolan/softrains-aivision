package discovery

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// probeHTTP checks if ip:port serves HTTP or HTTPS and extracts title/header metadata.
// Returns (info, portOpen).
func probeHTTP(ctx context.Context, ip string, port int, useTLS bool, timeout time.Duration) (*HTTPInfo, bool) {
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, false
	}
	conn.Close()

	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	urlStr := fmt.Sprintf("%s://%s/", scheme, addr)

	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // Cameras commonly use self-signed certificates.
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   timeout * 2,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, true
	}
	req.Header.Set("User-Agent", "softrains-video-detector/0.1")

	resp, err := client.Do(req)
	if err != nil {
		return nil, true
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	body := string(bodyBytes)

	info := &HTTPInfo{
		URL:        urlStr,
		Port:       port,
		TLS:        useTLS,
		StatusCode: resp.StatusCode,
		Server:     resp.Header.Get("Server"),
		AuthHeader: resp.Header.Get("WWW-Authenticate"),
	}

	if m := titleRe.FindStringSubmatch(body); len(m) == 2 {
		info.Title = strings.TrimSpace(collapseWhitespace(m[1]))
	}

	return info, true
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// inferVendorFromHTTP checks HTTP headers and title for known IP camera signatures.
func inferVendorFromHTTP(info *HTTPInfo) string {
	if info == nil {
		return ""
	}
	combined := strings.ToLower(info.Title + " " + info.Server + " " + info.AuthHeader)
	switch {
	case strings.Contains(combined, "amcrest"):
		return "Amcrest"
	case strings.Contains(combined, "dahua") || strings.Contains(combined, "web service"):
		return "Dahua/Amcrest"
	case strings.Contains(combined, "eufy") || strings.Contains(combined, "anker"):
		return "Eufy"
	case strings.Contains(combined, "hikvision") || strings.Contains(combined, "dnvrs-webs"):
		return "Hikvision"
	case strings.Contains(combined, "reolink"):
		return "Reolink"
	case strings.Contains(combined, "axis"):
		return "Axis"
	case strings.Contains(combined, "foscam"):
		return "Foscam"
	case strings.Contains(combined, "ipcam") || strings.Contains(combined, "network camera") || strings.Contains(combined, "ip camera"):
		return "Generic IP Camera"
	default:
		return ""
	}
}
