package discovery

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	realmRe = regexp.MustCompile(`(?i)realm="([^"]*)"`)
)

// probeRTSP connects to ip:port and sends an RTSP OPTIONS (and optional DESCRIBE) request.
// Returns (info, portOpen). If the TCP port is open but does not speak RTSP, info is nil and portOpen is true.
func probeRTSP(ctx context.Context, ip string, port int, timeout time.Duration) (*RTSPInfo, bool) {
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, false
	}
	defer conn.Close()

	status, headers, err := sendRTSPRequest(conn, "OPTIONS", fmt.Sprintf("rtsp://%s/", addr), 1, timeout)
	if err != nil || !strings.HasPrefix(strings.ToUpper(status), "RTSP/") {
		return nil, true
	}

	info := &RTSPInfo{
		Port:   port,
		Status: status,
		Server: headers["server"],
	}
	parseRTSPHeaders(info, headers)

	// If OPTIONS didn't expose auth/server metadata, send DESCRIBE to trigger 401/WWW-Authenticate or SDP.
	if !info.AuthRequired {
		descStatus, descHeaders, descErr := sendRTSPRequest(conn, "DESCRIBE", fmt.Sprintf("rtsp://%s/", addr), 2, timeout)
		if descErr != nil {
			// Some cameras close after OPTIONS; try once on a new connection.
			if conn2, err2 := dialer.DialContext(ctx, "tcp", addr); err2 == nil {
				descStatus, descHeaders, descErr = sendRTSPRequest(conn2, "DESCRIBE", fmt.Sprintf("rtsp://%s/", addr), 1, timeout)
				conn2.Close()
			}
		}
		if descErr == nil && strings.HasPrefix(strings.ToUpper(descStatus), "RTSP/") {
			parseRTSPHeaders(info, descHeaders)
			if strings.Contains(descStatus, " 401 ") {
				info.AuthRequired = true
			}
			// Eufy cameras typically serve RTSP at /live0 and may return 404 on "/".
			if strings.Contains(descStatus, " 404 ") && !info.AuthRequired {
				if conn3, err3 := dialer.DialContext(ctx, "tcp", addr); err3 == nil {
					liveStatus, liveHeaders, liveErr := sendRTSPRequest(conn3, "DESCRIBE", fmt.Sprintf("rtsp://%s/live0", addr), 1, timeout)
					conn3.Close()
					if liveErr == nil && strings.HasPrefix(strings.ToUpper(liveStatus), "RTSP/") {
						parseRTSPHeaders(info, liveHeaders)
						if strings.Contains(liveStatus, " 401 ") {
							info.AuthRequired = true
						}
						if strings.Contains(liveStatus, " 200 ") || strings.Contains(liveStatus, " 401 ") {
							info.SuggestedURLs = appendUnique(info.SuggestedURLs, fmt.Sprintf("rtsp://%s/live0", addr))
						}
					}
				}
			}
		}
	}

	return info, true
}

func sendRTSPRequest(conn net.Conn, method, uri string, cseq int, timeout time.Duration) (string, map[string]string, error) {
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return "", nil, err
	}

	var req strings.Builder
	fmt.Fprintf(&req, "%s %s RTSP/1.0\r\n", method, uri)
	fmt.Fprintf(&req, "CSeq: %d\r\n", cseq)
	req.WriteString("User-Agent: softrains-video-detector/0.1\r\n")
	if method == "DESCRIBE" {
		req.WriteString("Accept: application/sdp\r\n")
	}
	req.WriteString("\r\n")

	if _, err := io.WriteString(conn, req.String()); err != nil {
		return "", nil, err
	}

	reader := bufio.NewReader(io.LimitReader(conn, 8192))
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		return "", nil, err
	}
	statusLine = strings.TrimSpace(statusLine)

	headers := make(map[string]string)
	for {
		line, err := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			break
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.TrimSpace(v)
			// Keep the first WWW-Authenticate (often Digest over Basic) or prefer Digest.
			if key == "www-authenticate" {
				if existing, exists := headers[key]; exists {
					if strings.HasPrefix(strings.ToLower(val), "digest") && !strings.HasPrefix(strings.ToLower(existing), "digest") {
						headers[key] = val
					}
					continue
				}
			}
			headers[key] = val
		}
		if err != nil {
			break
		}
	}

	return statusLine, headers, nil
}

func parseRTSPHeaders(info *RTSPInfo, headers map[string]string) {
	if info.Server == "" && headers["server"] != "" {
		info.Server = headers["server"]
	}
	if pub := headers["public"]; pub != "" && len(info.Methods) == 0 {
		for _, part := range strings.Split(pub, ",") {
			m := strings.TrimSpace(part)
			if m != "" {
				info.Methods = appendUnique(info.Methods, m)
			}
		}
	}
	if auth := headers["www-authenticate"]; auth != "" {
		info.AuthRequired = true
		fields := strings.Fields(auth)
		if len(fields) > 0 {
			info.AuthScheme = fields[0]
		}
		if m := realmRe.FindStringSubmatch(auth); len(m) == 2 {
			info.AuthRealm = m[1]
		}
	}
	if strings.Contains(info.Status, " 401 ") {
		info.AuthRequired = true
	}
}
