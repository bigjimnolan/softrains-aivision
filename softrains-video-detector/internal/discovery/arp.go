package discovery

import (
	"bufio"
	"os"
	"strings"
)

// readARPTable parses Linux /proc/net/arp and returns IP -> lowercase MAC address for reachable hosts.
func readARPTable() map[string]string {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return map[string]string{}
	}
	defer f.Close()

	return parseARPTable(bufio.NewScanner(f))
}

func parseARPTable(scanner *bufio.Scanner) map[string]string {
	res := make(map[string]string)
	first := true
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if first {
			first = false
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		ip := fields[0]
		flags := fields[2]
		mac := strings.ToLower(fields[3])
		if flags == "0x0" || mac == "00:00:00:00:00:00" || mac == "" {
			continue
		}
		res[ip] = mac
	}
	return res
}

type ouiEntry struct {
	vendor   string
	isCamera bool
}

// knownCameraOUIs maps 3-byte MAC prefixes ("aa:bb:cc") to camera/IoT vendors.
// This catches headless cameras (e.g., Eufy cameras without a web UI or even before RTSP is enabled)
// as well as Amcrest/Dahua cameras.
var knownCameraOUIs = map[string]ouiEntry{
	// Amcrest Technologies
	"9c:8e:cd": {vendor: "Amcrest", isCamera: true},
	"a0:60:32": {vendor: "Amcrest", isCamera: true},

	// Zhejiang Dahua Technology (OEM manufacturer of Amcrest cameras)
	"00:12:16": {vendor: "Dahua/Amcrest", isCamera: true},
	"14:a7:8b": {vendor: "Dahua/Amcrest", isCamera: true},
	"24:52:6a": {vendor: "Dahua/Amcrest", isCamera: true},
	"38:af:29": {vendor: "Dahua/Amcrest", isCamera: true},
	"3c:ef:8c": {vendor: "Dahua/Amcrest", isCamera: true},
	"40:f4:13": {vendor: "Dahua/Amcrest", isCamera: true},
	"4c:11:bf": {vendor: "Dahua/Amcrest", isCamera: true},
	"64:fd:96": {vendor: "Dahua/Amcrest", isCamera: true},
	"6c:1c:71": {vendor: "Dahua/Amcrest", isCamera: true},
	"74:c9:29": {vendor: "Dahua/Amcrest", isCamera: true},
	"8c:e7:48": {vendor: "Dahua/Amcrest", isCamera: true},
	"90:02:a9": {vendor: "Dahua/Amcrest", isCamera: true},
	"a0:bd:1d": {vendor: "Dahua/Amcrest", isCamera: true},
	"b4:4c:3b": {vendor: "Dahua/Amcrest", isCamera: true},
	"b4:a3:82": {vendor: "Dahua/Amcrest", isCamera: true},
	"bc:32:5f": {vendor: "Dahua/Amcrest", isCamera: true},
	"c0:39:5a": {vendor: "Dahua/Amcrest", isCamera: true},
	"d4:43:0e": {vendor: "Dahua/Amcrest", isCamera: true},
	"e0:50:8b": {vendor: "Dahua/Amcrest", isCamera: true},
	"f4:b8:5e": {vendor: "Dahua/Amcrest", isCamera: true},
	"fc:5f:49": {vendor: "Dahua/Amcrest", isCamera: true},

	// Anker Innovations / Fantasia Trading (Eufy Security cameras & HomeBase)
	"04:17:b6": {vendor: "Eufy/Anker", isCamera: true},
	"10:2c:b1": {vendor: "Eufy/Anker", isCamera: true},
	"34:19:4d": {vendor: "Eufy/Anker", isCamera: true},
	"44:67:55": {vendor: "Eufy/Anker", isCamera: true},
	"6c:5a:b5": {vendor: "Eufy/Anker", isCamera: true},
	"8c:85:80": {vendor: "Eufy/Anker", isCamera: true},
	"98:8e:79": {vendor: "Eufy/Anker", isCamera: true},
	"b8:bc:5b": {vendor: "Eufy/Anker", isCamera: true},
	"c8:2e:47": {vendor: "Eufy/Anker", isCamera: true},
	"cc:40:85": {vendor: "Eufy/Anker", isCamera: true},
	"e0:09:bf": {vendor: "Eufy/Anker", isCamera: true},
	"f4:9e:ef": {vendor: "Eufy/Anker", isCamera: true},

	// Other common IP camera vendors
	"ec:71:db": {vendor: "Reolink", isCamera: true},
	"ac:cc:8e": {vendor: "Axis", isCamera: true},
	"00:40:8c": {vendor: "Axis", isCamera: true},
	"b8:a4:4f": {vendor: "Axis", isCamera: true},
	"2c:aa:8e": {vendor: "Wyze", isCamera: true},
	"7c:78:b2": {vendor: "Wyze", isCamera: true},
	"d0:3f:27": {vendor: "Wyze", isCamera: true},
	"c0:56:e3": {vendor: "Hikvision", isCamera: true},
	"bc:ad:28": {vendor: "Hikvision", isCamera: true},
	"44:19:b6": {vendor: "Hikvision", isCamera: true},
	"54:c4:15": {vendor: "Hikvision", isCamera: true},
}

func lookupMACVendor(mac string) (vendor string, isCamera bool) {
	normalized := strings.ToLower(strings.TrimSpace(mac))
	normalized = strings.ReplaceAll(normalized, "-", ":")
	if len(normalized) < 8 {
		return "", false
	}
	prefix := normalized[:8]
	if entry, ok := knownCameraOUIs[prefix]; ok {
		return entry.vendor, entry.isCamera
	}
	return "", false
}
