package discovery

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	wsDiscoveryAddr = "239.255.255.250:3702"
)

// discoverONVIF sends ONVIF WS-Discovery multicast probes and returns discovered devices keyed by IP.
func discoverONVIF(ctx context.Context, timeout time.Duration) (map[string]*ONVIFInfo, error) {
	results := make(map[string]*ONVIFInfo)

	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return results, err
	}
	defer conn.Close()

	dst, err := net.ResolveUDPAddr("udp4", wsDiscoveryAddr)
	if err != nil {
		return results, err
	}

	probeNVT := buildWSProbe("dn:NetworkVideoTransmitter")
	probeDevice := buildWSProbe("tds:Device")

	// Send probes twice for UDP reliability.
	_, _ = conn.WriteTo([]byte(probeNVT), dst)
	_, _ = conn.WriteTo([]byte(probeDevice), dst)

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetReadDeadline(deadline)

	go func() {
		select {
		case <-time.After(200 * time.Millisecond):
			_, _ = conn.WriteTo([]byte(probeNVT), dst)
		case <-ctx.Done():
		}
	}()

	buf := make([]byte, 16384)
	for {
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			break
		}
		udpAddr, ok := addr.(*net.UDPAddr)
		if !ok {
			continue
		}
		ip := udpAddr.IP.String()
		parsed := parseONVIFProbeMatch(buf[:n])
		if parsed == nil {
			continue
		}
		if existing, exists := results[ip]; exists {
			mergeONVIFInfo(existing, parsed)
		} else {
			results[ip] = parsed
		}
	}

	return results, nil
}

func buildWSProbe(types string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope"
            xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing"
            xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"
            xmlns:dn="http://www.onvif.org/ver10/network/wsdl"
            xmlns:tds="http://www.onvif.org/ver10/device/wsdl">
  <e:Header>
    <w:MessageID>uuid:%s</w:MessageID>
    <w:To e:mustUnderstand="true">urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To>
    <w:Action a:mustUnderstand="true" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action>
  </e:Header>
  <e:Body>
    <d:Probe>
      <d:Types>%s</d:Types>
    </d:Probe>
  </e:Body>
</e:Envelope>`, randomUUID(), types)
}

func randomUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// parseONVIFProbeMatch extracts ONVIF WS-Discovery ProbeMatch fields regardless of XML namespace prefixes.
func parseONVIFProbeMatch(data []byte) *ONVIFInfo {
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	info := &ONVIFInfo{}

	var inProbeMatch bool
	var currentElem string

	for {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if local == "probematch" {
				inProbeMatch = true
			}
			if inProbeMatch {
				currentElem = local
			}
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			if local == "probematch" {
				inProbeMatch = false
			}
			if local == currentElem {
				currentElem = ""
			}
		case xml.CharData:
			if !inProbeMatch || currentElem == "" {
				continue
			}
			text := strings.TrimSpace(string(t))
			if text == "" {
				continue
			}
			switch currentElem {
			case "xaddrs":
				for _, x := range strings.Fields(text) {
					info.XAddrs = appendUnique(info.XAddrs, x)
				}
			case "types":
				for _, tp := range strings.Fields(text) {
					info.Types = appendUnique(info.Types, tp)
				}
			case "scopes":
				for _, sc := range strings.Fields(text) {
					info.Scopes = appendUnique(info.Scopes, sc)
					parseONVIFScope(info, sc)
				}
			case "address":
				if info.UUID == "" {
					info.UUID = text
				}
			}
		}
	}

	if len(info.XAddrs) == 0 && len(info.Scopes) == 0 && info.UUID == "" {
		return nil
	}
	if !isONVIFDevice(info) {
		return nil
	}
	return info
}

// isONVIFDevice filters out non-camera WS-Discovery responders such as WSD printers and scanners.
func isONVIFDevice(info *ONVIFInfo) bool {
	for _, x := range info.XAddrs {
		if strings.Contains(strings.ToLower(x), "onvif") {
			return true
		}
	}
	for _, s := range info.Scopes {
		if strings.Contains(strings.ToLower(s), "onvif") {
			return true
		}
	}
	for _, t := range info.Types {
		lower := strings.ToLower(t)
		if strings.Contains(lower, "networkvideotransmitter") || strings.Contains(lower, "tds:device") {
			return true
		}
	}
	return false
}

func parseONVIFScope(info *ONVIFInfo, scope string) {
	lower := strings.ToLower(scope)
	extract := func(prefix string) (string, bool) {
		idx := strings.Index(lower, prefix)
		if idx == -1 {
			return "", false
		}
		raw := scope[idx+len(prefix):]
		decoded, err := url.PathUnescape(raw)
		if err != nil {
			decoded = raw
		}
		return strings.TrimSpace(decoded), true
	}

	if v, ok := extract("/hardware/"); ok && info.Hardware == "" {
		info.Hardware = v
	}
	if v, ok := extract("/name/"); ok && info.Name == "" {
		info.Name = v
	}
	if v, ok := extract("/location/"); ok && info.Location == "" {
		info.Location = v
	}
}

func mergeONVIFInfo(dst, src *ONVIFInfo) {
	for _, x := range src.XAddrs {
		dst.XAddrs = appendUnique(dst.XAddrs, x)
	}
	for _, t := range src.Types {
		dst.Types = appendUnique(dst.Types, t)
	}
	for _, s := range src.Scopes {
		dst.Scopes = appendUnique(dst.Scopes, s)
	}
	if dst.Hardware == "" {
		dst.Hardware = src.Hardware
	}
	if dst.Name == "" {
		dst.Name = src.Name
	}
	if dst.Location == "" {
		dst.Location = src.Location
	}
	if dst.UUID == "" {
		dst.UUID = src.UUID
	}
}
