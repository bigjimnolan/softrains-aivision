package discovery

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type onvifDeviceInfo struct {
	Manufacturer string
	Model        string
	Firmware     string
	Serial       string
}

// queryONVIFDeviceInfo calls ONVIF GetDeviceInformation on deviceURL to retrieve manufacturer/model/firmware/serial.
func queryONVIFDeviceInfo(ctx context.Context, client *http.Client, deviceURL string, cred Credential) (*onvifDeviceInfo, error) {
	body, status, err := sendONVIFSOAP(ctx, client, deviceURL,
		`<tds:GetDeviceInformation xmlns:tds="http://www.onvif.org/ver10/device/wsdl"/>`, cred)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || isSOAPAuthFault(body) {
		return nil, fmt.Errorf("onvif auth required")
	}
	if status >= 400 {
		return nil, fmt.Errorf("onvif GetDeviceInformation HTTP %d", status)
	}
	info := &onvifDeviceInfo{
		Manufacturer: extractXMLElementText(body, "manufacturer"),
		Model:        extractXMLElementText(body, "model"),
		Firmware:     extractXMLElementText(body, "firmwareversion"),
		Serial:       extractXMLElementText(body, "serialnumber"),
	}
	if info.Manufacturer == "" && info.Model == "" && info.Firmware == "" && info.Serial == "" {
		return nil, nil
	}
	return info, nil
}

// queryONVIFProfiles queries an ONVIF camera's Media service for enabled profiles, RTSP stream URIs, and snapshot URIs.
func queryONVIFProfiles(ctx context.Context, client *http.Client, xaddrs []string, cred Credential) ([]StreamProfile, error) {
	if len(xaddrs) == 0 {
		return nil, fmt.Errorf("no ONVIF xaddrs")
	}

	deviceURL := xaddrs[0]
	mediaURL := discoverONVIFMediaURL(ctx, client, deviceURL, cred)
	if mediaURL == "" {
		// Common fallback for Amcrest/Dahua ONVIF devices.
		if u, err := url.Parse(deviceURL); err == nil {
			u.Path = "/onvif/media_service"
			mediaURL = u.String()
		} else {
			mediaURL = deviceURL
		}
	}

	body, status, err := sendONVIFSOAP(ctx, client, mediaURL,
		`<trt:GetProfiles xmlns:trt="http://www.onvif.org/ver10/media/wsdl"/>`, cred)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || isSOAPAuthFault(body) {
		return nil, fmt.Errorf("onvif auth required")
	}
	if status >= 400 {
		return nil, fmt.Errorf("onvif GetProfiles HTTP %d", status)
	}

	rawProfiles := parseONVIFProfilesXML(body)
	if len(rawProfiles) == 0 {
		return nil, nil
	}

	var results []StreamProfile
	for _, rp := range rawProfiles {
		sp := StreamProfile{
			Name:       rp.name,
			Codec:      rp.codec,
			Resolution: rp.resolution,
			FPS:        rp.fps,
			Source:     "onvif",
		}

		// Query GetStreamUri for this profile token.
		streamReq := fmt.Sprintf(`<trt:GetStreamUri xmlns:trt="http://www.onvif.org/ver10/media/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema">
  <trt:StreamSetup>
    <tt:Stream>RTP-Unicast</tt:Stream>
    <tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport>
  </trt:StreamSetup>
  <trt:ProfileToken>%s</trt:ProfileToken>
</trt:GetStreamUri>`, xmlEscape(rp.token))

		if sBody, sStatus, sErr := sendONVIFSOAP(ctx, client, mediaURL, streamReq, cred); sErr == nil && sStatus < 400 {
			if uri := extractXMLElementText(sBody, "uri"); uri != "" {
				sp.rawRTSPURL = uri
				sp.RTSPURL = sanitizeURL(uri)
				ch, sub := parseChannelSubtypeFromURL(sp.RTSPURL)
				sp.Channel = ch
				sp.Subtype = sub
			}
		}

		// Query GetSnapshotUri for this profile token.
		snapReq := fmt.Sprintf(`<trt:GetSnapshotUri xmlns:trt="http://www.onvif.org/ver10/media/wsdl">
  <trt:ProfileToken>%s</trt:ProfileToken>
</trt:GetSnapshotUri>`, xmlEscape(rp.token))

		if snapBody, snapStatus, snapErr := sendONVIFSOAP(ctx, client, mediaURL, snapReq, cred); snapErr == nil && snapStatus < 400 {
			if uri := extractXMLElementText(snapBody, "uri"); uri != "" {
				sp.rawSnapshotURL = uri
				sp.SnapshotURL = sanitizeURL(uri)
			}
		}

		if sp.RTSPURL != "" || sp.SnapshotURL != "" {
			results = append(results, sp)
		}
	}

	return results, nil
}

func discoverONVIFMediaURL(ctx context.Context, client *http.Client, deviceURL string, cred Credential) string {
	capReq := `<tds:GetCapabilities xmlns:tds="http://www.onvif.org/ver10/device/wsdl">
  <tds:Category>Media</tds:Category>
</tds:GetCapabilities>`
	body, status, err := sendONVIFSOAP(ctx, client, deviceURL, capReq, cred)
	if err != nil || status >= 400 {
		return ""
	}
	return parseONVIFMediaXAddr(body)
}

func sendONVIFSOAP(ctx context.Context, client *http.Client, endpoint, innerBody string, cred Credential) ([]byte, int, error) {
	envelope := buildONVIFSOAPEnvelope(innerBody, cred)

	doPost := func(authHeader string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(envelope)))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		return client.Do(req)
	}

	resp, err := doPost("")
	if err != nil {
		return nil, 0, err
	}

	// Some ONVIF devices also enforce HTTP Digest auth in addition to WS-Security.
	if resp.StatusCode == http.StatusUnauthorized && (cred.Username != "" || cred.Password != "") {
		wwwAuth := selectBestAuthHeader(resp.Header.Values("WWW-Authenticate"))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		var authHeader string
		lower := strings.ToLower(wwwAuth)
		if strings.Contains(lower, "digest ") {
			if u, parseErr := url.Parse(endpoint); parseErr == nil {
				authHeader = buildDigestAuthHeader(http.MethodPost, u.RequestURI(), cred.Username, cred.Password, parseDigestChallenge(wwwAuth))
			}
		} else if wwwAuth != "" {
			authHeader = buildBasicAuthHeader(cred.Username, cred.Password)
		}
		if authHeader != "" {
			resp, err = doPost(authHeader)
			if err != nil {
				return nil, 0, err
			}
		} else {
			return nil, http.StatusUnauthorized, nil
		}
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	return data, resp.StatusCode, readErr
}

func buildONVIFSOAPEnvelope(innerBody string, cred Credential) string {
	var header string
	if cred.Username != "" || cred.Password != "" {
		nonce := make([]byte, 16)
		_, _ = rand.Read(nonce)
		created := time.Now().UTC().Format("2006-01-02T15:04:05Z")

		h := sha1.New()
		h.Write(nonce)
		h.Write([]byte(created))
		h.Write([]byte(cred.Password))
		digest := base64.StdEncoding.EncodeToString(h.Sum(nil))
		nonceB64 := base64.StdEncoding.EncodeToString(nonce)

		header = fmt.Sprintf(`<s:Header>
  <wsse:Security xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"
                 xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">
    <wsse:UsernameToken>
      <wsse:Username>%s</wsse:Username>
      <wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">%s</wsse:Password>
      <wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</wsse:Nonce>
      <wsu:Created>%s</wsu:Created>
    </wsse:UsernameToken>
  </wsse:Security>
</s:Header>`, xmlEscape(cred.Username), digest, nonceB64, created)
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope">
%s
<s:Body>
%s
</s:Body>
</s:Envelope>`, header, innerBody)
}

type rawONVIFProfile struct {
	token      string
	name       string
	codec      string
	resolution string
	fps        int
}

func parseONVIFProfilesXML(data []byte) []rawONVIFProfile {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var profiles []rawONVIFProfile
	var cur *rawONVIFProfile
	var inVideoEnc bool
	var inRes bool
	var inRate bool
	var width, height int
	var curElem string

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "profiles":
				p := rawONVIFProfile{}
				for _, attr := range t.Attr {
					if strings.EqualFold(attr.Name.Local, "token") {
						p.token = attr.Value
					}
				}
				profiles = append(profiles, p)
				cur = &profiles[len(profiles)-1]
				width, height = 0, 0
			case "videoencoderconfiguration":
				inVideoEnc = true
			case "resolution":
				if inVideoEnc {
					inRes = true
				}
			case "ratecontrol":
				if inVideoEnc {
					inRate = true
				}
			}
			curElem = local
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "profiles":
				if cur != nil && width > 0 && height > 0 {
					cur.resolution = fmt.Sprintf("%dx%d", width, height)
				}
				cur = nil
				inVideoEnc = false
				inRes = false
				inRate = false
			case "videoencoderconfiguration":
				inVideoEnc = false
				inRes = false
				inRate = false
			case "resolution":
				inRes = false
			case "ratecontrol":
				inRate = false
			}
			curElem = ""
		case xml.CharData:
			if cur == nil || curElem == "" {
				continue
			}
			text := strings.TrimSpace(string(t))
			if text == "" {
				continue
			}
			switch {
			case curElem == "name" && !inVideoEnc && cur.name == "":
				cur.name = text
			case curElem == "encoding" && inVideoEnc && cur.codec == "":
				cur.codec = text
			case curElem == "width" && inRes:
				width, _ = strconv.Atoi(text)
			case curElem == "height" && inRes:
				height, _ = strconv.Atoi(text)
			case curElem == "frameratelimit" && inRate:
				cur.fps, _ = strconv.Atoi(text)
			}
		}
	}

	var valid []rawONVIFProfile
	for _, p := range profiles {
		if p.token != "" {
			valid = append(valid, p)
		}
	}
	return valid
}

func parseONVIFMediaXAddr(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var inMedia bool
	var curElem string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if local == "media" {
				inMedia = true
			}
			curElem = local
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			if local == "media" {
				inMedia = false
			}
			curElem = ""
		case xml.CharData:
			if inMedia && curElem == "xaddr" {
				if val := strings.TrimSpace(string(t)); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func extractXMLElementText(data []byte, targetLocal string) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	targetLocal = strings.ToLower(targetLocal)
	var curElem string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			curElem = strings.ToLower(t.Name.Local)
		case xml.EndElement:
			curElem = ""
		case xml.CharData:
			if curElem == targetLocal {
				if val := strings.TrimSpace(string(t)); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func isSOAPAuthFault(data []byte) bool {
	lower := strings.ToLower(string(data))
	return strings.Contains(lower, "notauthorized") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "sender") && strings.Contains(lower, "auth")
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
