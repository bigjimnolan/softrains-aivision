package discovery

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var digestParamRe = regexp.MustCompile(`([a-zA-Z0-9_-]+)\s*=\s*(?:"([^"]*)"|([^\s,]*))`)

// parseDigestChallenge parses a WWW-Authenticate: Digest ... header into key/value pairs.
func parseDigestChallenge(header string) map[string]string {
	params := make(map[string]string)
	idx := strings.Index(strings.ToLower(header), "digest ")
	if idx == -1 {
		return params
	}
	rest := header[idx+len("digest "):]
	for _, m := range digestParamRe.FindAllStringSubmatch(rest, -1) {
		key := strings.ToLower(m[1])
		val := m[2]
		if val == "" {
			val = m[3]
		}
		params[key] = val
	}
	return params
}

// buildDigestAuthHeader constructs an RFC 2617 / 7616 Digest Authorization header for HTTP or RTSP.
func buildDigestAuthHeader(method, uri, username, password string, challenge map[string]string) string {
	realm := challenge["realm"]
	nonce := challenge["nonce"]
	qop := challenge["qop"]
	opaque := challenge["opaque"]
	alg := strings.ToUpper(challenge["algorithm"])
	if alg == "" {
		alg = "MD5"
	}

	hashFn := func(s string) string {
		if strings.HasPrefix(alg, "SHA-256") {
			sum := sha256.Sum256([]byte(s))
			return hex.EncodeToString(sum[:])
		}
		sum := md5.Sum([]byte(s))
		return hex.EncodeToString(sum[:])
	}

	cnonceBytes := make([]byte, 8)
	_, _ = rand.Read(cnonceBytes)
	cnonce := hex.EncodeToString(cnonceBytes)
	nc := "00000001"

	ha1 := hashFn(fmt.Sprintf("%s:%s:%s", username, realm, password))
	if strings.HasSuffix(alg, "-SESS") {
		ha1 = hashFn(fmt.Sprintf("%s:%s:%s", ha1, nonce, cnonce))
	}
	ha2 := hashFn(fmt.Sprintf("%s:%s", method, uri))

	var response string
	selectedQop := ""
	if qop != "" {
		for _, opt := range strings.Split(qop, ",") {
			if strings.TrimSpace(opt) == "auth" {
				selectedQop = "auth"
				break
			}
		}
	}

	if selectedQop != "" {
		response = hashFn(fmt.Sprintf("%s:%s:%s:%s:%s:%s", ha1, nonce, nc, cnonce, selectedQop, ha2))
	} else {
		response = hashFn(fmt.Sprintf("%s:%s:%s", ha1, nonce, ha2))
	}

	var parts []string
	parts = append(parts,
		fmt.Sprintf(`username="%s"`, username),
		fmt.Sprintf(`realm="%s"`, realm),
		fmt.Sprintf(`nonce="%s"`, nonce),
		fmt.Sprintf(`uri="%s"`, uri),
		fmt.Sprintf(`response="%s"`, response),
	)
	if selectedQop != "" {
		parts = append(parts,
			fmt.Sprintf(`qop=%s`, selectedQop),
			fmt.Sprintf(`nc=%s`, nc),
			fmt.Sprintf(`cnonce="%s"`, cnonce),
		)
	}
	if opaque != "" {
		parts = append(parts, fmt.Sprintf(`opaque="%s"`, opaque))
	}
	if challenge["algorithm"] != "" {
		parts = append(parts, fmt.Sprintf(`algorithm=%s`, challenge["algorithm"]))
	}

	return "Digest " + strings.Join(parts, ", ")
}

func buildBasicAuthHeader(username, password string) string {
	token := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	return "Basic " + token
}

// httpGetWithAuth performs an HTTP GET and automatically retries once with Digest or Basic auth on 401.
func httpGetWithAuth(ctx context.Context, client *http.Client, rawURL string, cred Credential, maxBytes int64) (statusCode int, contentType string, body []byte, err error) {
	doReq := func(authHeader string) (*http.Response, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("User-Agent", "softrains-video-detector/0.1")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		return client.Do(req)
	}

	resp, err := doReq("")
	if err != nil {
		return 0, "", nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized && (cred.Username != "" || cred.Password != "") {
		wwwAuth := selectBestAuthHeader(resp.Header.Values("WWW-Authenticate"))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		var authHeader string
		lower := strings.ToLower(wwwAuth)
		if strings.Contains(lower, "digest ") {
			u, parseErr := url.Parse(rawURL)
			if parseErr != nil {
				return http.StatusUnauthorized, "", nil, parseErr
			}
			uri := u.RequestURI()
			challenge := parseDigestChallenge(wwwAuth)
			authHeader = buildDigestAuthHeader(http.MethodGet, uri, cred.Username, cred.Password, challenge)
		} else if strings.Contains(lower, "basic") || wwwAuth != "" {
			authHeader = buildBasicAuthHeader(cred.Username, cred.Password)
		}

		if authHeader != "" {
			resp, err = doReq(authHeader)
			if err != nil {
				return 0, "", nil, err
			}
		} else {
			return http.StatusUnauthorized, "", nil, nil
		}
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if readErr != nil {
		return resp.StatusCode, resp.Header.Get("Content-Type"), nil, readErr
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), data, nil
}

func selectBestAuthHeader(values []string) string {
	for _, v := range values {
		if strings.Contains(strings.ToLower(v), "digest ") {
			return v
		}
	}
	if len(values) > 0 {
		return values[0]
	}
	return ""
}

// rtspDescribeWithAuth sends an RTSP DESCRIBE request, retrying with Digest or Basic auth on 401.
// Returns HTTP-like status code (200, 401, 404, etc.), SDP body (if 200), and error.
func rtspDescribeWithAuth(ctx context.Context, ip string, port int, path string, cred Credential, timeout time.Duration) (statusCode int, sdp string, err error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	uri := fmt.Sprintf("rtsp://%s%s", addr, path)

	send := func(authHeader string) (int, map[string]string, string, error) {
		dialer := net.Dialer{Timeout: timeout}
		conn, dialErr := dialer.DialContext(ctx, "tcp", addr)
		if dialErr != nil {
			return 0, nil, "", dialErr
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(timeout))

		var req strings.Builder
		fmt.Fprintf(&req, "DESCRIBE %s RTSP/1.0\r\n", uri)
		req.WriteString("CSeq: 1\r\n")
		req.WriteString("User-Agent: softrains-video-detector/0.1\r\n")
		req.WriteString("Accept: application/sdp\r\n")
		if authHeader != "" {
			fmt.Fprintf(&req, "Authorization: %s\r\n", authHeader)
		}
		req.WriteString("\r\n")

		if _, wErr := io.WriteString(conn, req.String()); wErr != nil {
			return 0, nil, "", wErr
		}

		reader := bufio.NewReader(io.LimitReader(conn, 32768))
		statusLine, rErr := reader.ReadString('\n')
		if rErr != nil {
			return 0, nil, "", rErr
		}
		code := parseStatusCode(statusLine)

		headers := make(map[string]string)
		for {
			line, lErr := reader.ReadString('\n')
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				break
			}
			if k, v, ok := strings.Cut(trimmed, ":"); ok {
				key := strings.ToLower(strings.TrimSpace(k))
				val := strings.TrimSpace(v)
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
			if lErr != nil {
				break
			}
		}

		var body string
		if clStr := headers["content-length"]; clStr != "" {
			if cl, convErr := strconv.Atoi(clStr); convErr == nil && cl > 0 && cl <= 16384 {
				buf := make([]byte, cl)
				n, _ := io.ReadFull(reader, buf)
				body = string(buf[:n])
			}
		}
		return code, headers, body, nil
	}

	code, headers, body, err := send("")
	if err != nil {
		return 0, "", err
	}
	if code == 401 && (cred.Username != "" || cred.Password != "") {
		wwwAuth := headers["www-authenticate"]
		lower := strings.ToLower(wwwAuth)
		var authHeader string
		if strings.Contains(lower, "digest ") {
			challenge := parseDigestChallenge(wwwAuth)
			authHeader = buildDigestAuthHeader("DESCRIBE", uri, cred.Username, cred.Password, challenge)
		} else {
			authHeader = buildBasicAuthHeader(cred.Username, cred.Password)
		}
		code, _, body, err = send(authHeader)
		if err != nil {
			return 0, "", err
		}
	}

	return code, body, nil
}

func parseStatusCode(statusLine string) int {
	fields := strings.Fields(statusLine)
	if len(fields) < 2 {
		return 0
	}
	code, _ := strconv.Atoi(fields[1])
	return code
}

// withURLCredentials injects username/password into a URL for authenticated requests/ffmpeg calls.
func withURLCredentials(rawURL string, cred Credential) string {
	if cred.Username == "" && cred.Password == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.User = url.UserPassword(cred.Username, cred.Password)
	return u.String()
}

// sanitizeURL removes any embedded username/password (userinfo or query parameters)
// before emitting URLs to JSON output or logs.
func sanitizeURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		changed := false
		for key := range q {
			lower := strings.ToLower(key)
			if lower == "password" || lower == "passwd" || lower == "pwd" || lower == "pass" {
				q.Del(key)
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}
