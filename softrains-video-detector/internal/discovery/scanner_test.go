package discovery

import (
	"bufio"
	"encoding/binary"
	"strings"
	"testing"
)

func TestExpandCIDR(t *testing.T) {
	t.Run("slash28", func(t *testing.T) {
		prefix, hosts, err := expandCIDR("192.168.68.0/28")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if prefix.String() != "192.168.68.0/28" {
			t.Fatalf("got prefix %q, want 192.168.68.0/28", prefix.String())
		}
		if len(hosts) != 14 {
			t.Fatalf("got %d hosts, want 14", len(hosts))
		}
		if hosts[0] != "192.168.68.1" || hosts[len(hosts)-1] != "192.168.68.14" {
			t.Fatalf("unexpected range: %s .. %s", hosts[0], hosts[len(hosts)-1])
		}
	})

	t.Run("slash24", func(t *testing.T) {
		_, hosts, err := expandCIDR("192.168.68.0/24")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(hosts) != 254 {
			t.Fatalf("got %d hosts, want 254", len(hosts))
		}
	})

	t.Run("singleIP", func(t *testing.T) {
		_, hosts, err := expandCIDR("192.168.68.114")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(hosts) != 1 || hosts[0] != "192.168.68.114" {
			t.Fatalf("got %v, want [192.168.68.114]", hosts)
		}
	})

	t.Run("tooLarge", func(t *testing.T) {
		if _, _, err := expandCIDR("10.0.0.0/8"); err == nil {
			t.Fatal("expected error for /8 CIDR")
		}
	})
}

func TestParseONVIFProbeMatch(t *testing.T) {
	sample := `<?xml version="1.0" encoding="UTF-8"?>
<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery">
  <SOAP-ENV:Body>
    <d:ProbeMatches>
      <d:ProbeMatch>
        <wsa:EndpointReference>
          <wsa:Address>urn:uuid:1234-5678</wsa:Address>
        </wsa:EndpointReference>
        <d:Types>dn:NetworkVideoTransmitter</d:Types>
        <d:Scopes>onvif://www.onvif.org/name/Amcrest%20IP4M onvif://www.onvif.org/hardware/IP4M-1041B onvif://www.onvif.org/location/Garage</d:Scopes>
        <d:XAddrs>http://192.168.68.114/onvif/device_service</d:XAddrs>
      </d:ProbeMatch>
    </d:ProbeMatches>
  </SOAP-ENV:Body>
</SOAP-ENV:Envelope>`

	info := parseONVIFProbeMatch([]byte(sample))
	if info == nil {
		t.Fatal("expected non-nil ONVIFInfo")
	}
	if info.Hardware != "IP4M-1041B" {
		t.Errorf("got hardware %q, want IP4M-1041B", info.Hardware)
	}
	if info.Name != "Amcrest IP4M" {
		t.Errorf("got name %q, want Amcrest IP4M", info.Name)
	}
	if info.Location != "Garage" {
		t.Errorf("got location %q, want Garage", info.Location)
	}
	if len(info.XAddrs) != 1 || info.XAddrs[0] != "http://192.168.68.114/onvif/device_service" {
		t.Errorf("unexpected XAddrs: %v", info.XAddrs)
	}
}

func TestParseDHIPResponse(t *testing.T) {
	payload := []byte(`{"mac":"9c:8e:cd:11:22:33","method":"client.notifyDevInfo","params":{"deviceInfo":{"DeviceType":"IP4M-1041B","Vendor":"Amcrest","SerialNo":"AMC12345","Version":"2.800.00AC","MachineName":"FrontDoor","HttpPort":80,"Port":37777,"IPv4Address":{"IPAddress":"192.168.68.114"}}}}`)
	pkt := make([]byte, 32+len(payload))
	binary.LittleEndian.PutUint32(pkt[0:4], 32)
	copy(pkt[4:8], "DHIP")
	binary.LittleEndian.PutUint32(pkt[16:20], uint32(len(payload)))
	binary.LittleEndian.PutUint32(pkt[24:28], uint32(len(payload)))
	copy(pkt[32:], payload)

	info, ip := parseDHIPResponse(pkt)
	if info == nil {
		t.Fatal("expected non-nil DahuaInfo")
	}
	if ip != "192.168.68.114" {
		t.Errorf("got ip %q, want 192.168.68.114", ip)
	}
	if info.DeviceType != "IP4M-1041B" || info.Vendor != "Amcrest" || info.SerialNo != "AMC12345" {
		t.Errorf("unexpected DahuaInfo: %+v", info)
	}

	// Our own search request should be ignored.
	if selfInfo, _ := parseDHIPResponse(buildDHIPDiscoverPacket()); selfInfo != nil {
		t.Fatalf("expected echoed search packet to be ignored, got %+v", selfInfo)
	}
}

func TestParseARPTableAndOUI(t *testing.T) {
	raw := `IP address       HW type     Flags       HW address            Mask     Device
192.168.68.1     0x1         0x2         aa:bb:cc:dd:ee:ff     *        wlp108s0
192.168.68.114   0x1         0x2         9C:8E:CD:11:22:33     *        wlp108s0
192.168.68.120   0x1         0x0         00:00:00:00:00:00     *        wlp108s0
192.168.68.130   0x1         0x2         8c:85:80:44:55:66     *        wlp108s0
`
	table := parseARPTable(bufio.NewScanner(strings.NewReader(raw)))
	if len(table) != 3 {
		t.Fatalf("got %d ARP entries, want 3", len(table))
	}
	if v, ok := lookupMACVendor(table["192.168.68.114"]); !ok || v != "Amcrest" {
		t.Errorf("got (%q, %v), want (Amcrest, true)", v, ok)
	}
	if v, ok := lookupMACVendor(table["192.168.68.130"]); !ok || v != "Eufy/Anker" {
		t.Errorf("got (%q, %v), want (Eufy/Anker, true)", v, ok)
	}
	if _, ok := lookupMACVendor(table["192.168.68.1"]); ok {
		t.Errorf("expected unknown MAC not to match camera OUI")
	}
}

func TestBuildCameraRecordHeadlessEufy(t *testing.T) {
	hr := &hostProbeResult{
		rtsp: &RTSPInfo{
			Port:    554,
			Status:  "RTSP/1.0 200 OK",
			Methods: []string{"OPTIONS", "DESCRIBE", "SETUP", "PLAY", "TEARDOWN"},
		},
		openPorts: []int{554},
	}

	cam, ok := buildCameraRecord("192.168.68.130", "8c:85:80:44:55:66", hr, nil, nil, false)
	if !ok {
		t.Fatal("expected headless Eufy camera to match")
	}
	if cam.HasWebUI {
		t.Error("expected HasWebUI=false")
	}
	if !cam.RTSPEnabled {
		t.Error("expected RTSPEnabled=true")
	}
	if cam.Vendor != "Eufy/Anker" {
		t.Errorf("got vendor %q, want Eufy/Anker", cam.Vendor)
	}
	if len(cam.RTSP.SuggestedURLs) == 0 || !strings.HasSuffix(cam.RTSP.SuggestedURLs[0], "/live0") {
		t.Errorf("expected Eufy /live0 suggested URL, got %v", cam.RTSP.SuggestedURLs)
	}
}

func TestBuildCameraRecordSkipsGenericHTTP(t *testing.T) {
	hr := &hostProbeResult{
		http: &HTTPInfo{
			URL:        "http://192.168.68.1:80/",
			Port:       80,
			StatusCode: 200,
			Title:      "Deco Router",
		},
		openPorts: []int{80},
	}

	if _, ok := buildCameraRecord("192.168.68.1", "aa:bb:cc:11:22:33", hr, nil, nil, false); ok {
		t.Fatal("expected non-camera HTTP device to be excluded when includeAll=false")
	}
	if _, ok := buildCameraRecord("192.168.68.1", "aa:bb:cc:11:22:33", hr, nil, nil, true); !ok {
		t.Fatal("expected HTTP device to be included when includeAll=true")
	}
}

func TestParseONVIFRejectsWSDPrinter(t *testing.T) {
	printer := `<?xml version="1.0" encoding="UTF-8"?>
<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope"
  xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
  xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery">
  <SOAP-ENV:Body>
    <d:ProbeMatches>
      <d:ProbeMatch>
        <wsa:EndpointReference><wsa:Address>urn:uuid:0000-printer</wsa:Address></wsa:EndpointReference>
        <d:Types>wsdp:Device wprt:PrintDeviceType wscn:ScanDeviceType</d:Types>
        <d:XAddrs>http://192.168.68.85:80/wsd/pnpx-metadata.cgi</d:XAddrs>
      </d:ProbeMatch>
    </d:ProbeMatches>
  </SOAP-ENV:Body>
</SOAP-ENV:Envelope>`

	if info := parseONVIFProbeMatch([]byte(printer)); info != nil {
		t.Fatalf("expected WSD printer to be filtered out, got %+v", info)
	}
}

func TestBuildCameraRecordAmcrestSmartHomeNormalization(t *testing.T) {
	hr := &hostProbeResult{
		rtsp:      &RTSPInfo{Port: 554, Status: "RTSP/1.0 401 Unauthorized", AuthRequired: true},
		dahuaTCP:  true,
		openPorts: []int{80, 554, 37777},
	}
	dahua := &DahuaInfo{
		DeviceType:  "ASH22-W",
		Vendor:      "General",
		SerialNo:    "Z16E3F8E52EB2",
		Version:     "2.680.00AC009.0.R",
		MachineName: "Garage",
	}

	cam, ok := buildCameraRecord("192.168.68.62", "a0:60:32:03:02:98", hr, nil, dahua, false)
	if !ok {
		t.Fatal("expected Amcrest SmartHome camera to match")
	}
	if cam.Vendor != "Amcrest" {
		t.Errorf("got vendor %q, want Amcrest", cam.Vendor)
	}
	if cam.HasWebUI {
		t.Error("expected HasWebUI=false")
	}
	if len(cam.RTSP.SuggestedURLs) == 0 || !strings.Contains(cam.RTSP.SuggestedURLs[0], "/cam/realmonitor?channel=1&subtype=0") {
		t.Errorf("expected Amcrest suggested RTSP URL, got %v", cam.RTSP.SuggestedURLs)
	}
}
