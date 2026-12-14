package discovery

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout          = 1 * time.Second
	defaultMulticastTimeout = 2 * time.Second
	defaultConcurrency      = 128
)

// Scan discovers cameras on the configured CIDR range and returns structured metadata.
func Scan(ctx context.Context, opts Options) (*ScanResult, error) {
	start := time.Now()

	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MulticastTimeout <= 0 {
		opts.MulticastTimeout = defaultMulticastTimeout
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = defaultConcurrency
	}

	cidr := strings.TrimSpace(opts.CIDR)
	if cidr == "" || strings.EqualFold(cidr, "auto") {
		detected, err := DetectLocalCIDR()
		if err != nil {
			return nil, fmt.Errorf("auto-detect CIDR: %w", err)
		}
		cidr = detected
	}

	prefix, hosts, err := expandCIDR(cidr)
	if err != nil {
		return nil, err
	}

	// Run multicast/broadcast discovery concurrently with active IP scanning.
	var (
		onvifMap map[string]*ONVIFInfo
		dahuaMap map[string]*DahuaInfo
		mcastWG  sync.WaitGroup
	)
	if opts.EnableMulticast {
		mcastWG.Add(2)
		go func() {
			defer mcastWG.Done()
			res, _ := discoverONVIF(ctx, opts.MulticastTimeout)
			onvifMap = res
		}()
		go func() {
			defer mcastWG.Done()
			res, _ := discoverDahua(ctx, opts.MulticastTimeout)
			dahuaMap = res
		}()
	}

	// Active scan across all IPs in the CIDR range.
	hostResults := scanHosts(ctx, hosts, opts.Timeout, opts.Concurrency)

	mcastWG.Wait()

	// Read the kernel ARP table after active probing so newly-contacted LAN hosts have MAC addresses.
	arpTable := readARPTable()

	// Collect all candidate IPs within the target CIDR.
	candidateSet := make(map[string]struct{})
	for ip := range hostResults {
		candidateSet[ip] = struct{}{}
	}
	for ip := range onvifMap {
		if addr, err := netip.ParseAddr(ip); err == nil && prefix.Contains(addr) {
			candidateSet[ip] = struct{}{}
		}
	}
	for ip := range dahuaMap {
		if addr, err := netip.ParseAddr(ip); err == nil && prefix.Contains(addr) {
			candidateSet[ip] = struct{}{}
		}
	}
	for ip, mac := range arpTable {
		addr, err := netip.ParseAddr(ip)
		if err != nil || !prefix.Contains(addr) {
			continue
		}
		if _, isCam := lookupMACVendor(mac); isCam {
			candidateSet[ip] = struct{}{}
		}
	}

	var cameras []Camera
	for ip := range candidateSet {
		hr := hostResults[ip]
		onvif := onvifMap[ip]
		dahua := dahuaMap[ip]
		mac := arpTable[ip]
		if mac == "" && dahua != nil && dahua.MAC != "" {
			mac = dahua.MAC
		}

		cam, matched := buildCameraRecord(ip, mac, hr, onvif, dahua, opts.IncludeAll)
		if !matched {
			continue
		}
		cameras = append(cameras, cam)
	}

	// Resolve reverse DNS hostnames concurrently for matched cameras.
	resolveHostnames(ctx, cameras, opts.Timeout)

	// Final vendor refinement using reverse DNS hostname if still unknown (e.g., "Amcrest-...", "eufy-...").
	for i := range cameras {
		refineCameraMetadata(&cameras[i])
	}

	// Sort deterministically by IP address.
	sort.Slice(cameras, func(i, j int) bool {
		a, errA := netip.ParseAddr(cameras[i].IP)
		b, errB := netip.ParseAddr(cameras[j].IP)
		if errA != nil || errB != nil {
			return cameras[i].IP < cameras[j].IP
		}
		return a.Compare(b) < 0
	})

	// Probe enabled channels/subtypes and attempt direct HTTP -> RTSP JPEG screengrabs.
	probeCamerasStreamsAndCapture(ctx, cameras, opts)

	activeCount := 0
	for _, c := range cameras {
		if c.Active {
			activeCount++
		}
	}

	if cameras == nil {
		cameras = []Camera{}
	}

	return &ScanResult{
		CIDR:           prefix.Masked().String(),
		ScannedHosts:   len(hosts),
		ScanDurationMs: time.Since(start).Milliseconds(),
		Timestamp:      time.Now().Format(time.RFC3339),
		CameraCount:    len(cameras),
		ActiveCount:    activeCount,
		Cameras:        cameras,
	}, nil
}

type hostProbeResult struct {
	rtsp      *RTSPInfo
	http      *HTTPInfo
	dahuaTCP  bool
	openPorts []int
}

func scanHosts(ctx context.Context, hosts []string, timeout time.Duration, concurrency int) map[string]*hostProbeResult {
	jobs := make(chan string, len(hosts))
	for _, h := range hosts {
		jobs <- h
	}
	close(jobs)

	if concurrency > len(hosts) && len(hosts) > 0 {
		concurrency = len(hosts)
	}

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		results = make(map[string]*hostProbeResult)
	)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ip := range jobs {
				if ctx.Err() != nil {
					return
				}
				res := probeSingleHost(ctx, ip, timeout)
				if res != nil {
					mu.Lock()
					results[ip] = res
					mu.Unlock()
				}
			}
		}()
	}

	wg.Wait()
	return results
}

// probeSingleHost probes camera-relevant ports on a single IP concurrently so offline IPs only wait ~1 timeout.
func probeSingleHost(ctx context.Context, ip string, timeout time.Duration) *hostProbeResult {
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		rtsp554   *RTSPInfo
		rtsp8554  *RTSPInfo
		http80    *HTTPInfo
		http443   *HTTPInfo
		http8080  *HTTPInfo
		http8000  *HTTPInfo
		dahuaTCP  bool
		openPorts []int
	)

	addPort := func(p int) {
		mu.Lock()
		openPorts = append(openPorts, p)
		mu.Unlock()
	}

	wg.Add(7)
	go func() {
		defer wg.Done()
		info, open := probeRTSP(ctx, ip, 554, timeout)
		if open {
			addPort(554)
		}
		rtsp554 = info
	}()
	go func() {
		defer wg.Done()
		info, open := probeRTSP(ctx, ip, 8554, timeout)
		if open {
			addPort(8554)
		}
		rtsp8554 = info
	}()
	go func() {
		defer wg.Done()
		info, open := probeHTTP(ctx, ip, 80, false, timeout)
		if open {
			addPort(80)
		}
		http80 = info
	}()
	go func() {
		defer wg.Done()
		info, open := probeHTTP(ctx, ip, 443, true, timeout)
		if open {
			addPort(443)
		}
		http443 = info
	}()
	go func() {
		defer wg.Done()
		info, open := probeHTTP(ctx, ip, 8080, false, timeout)
		if open {
			addPort(8080)
		}
		http8080 = info
	}()
	go func() {
		defer wg.Done()
		info, open := probeHTTP(ctx, ip, 8000, false, timeout)
		if open {
			addPort(8000)
		}
		http8000 = info
	}()
	go func() {
		defer wg.Done()
		if probeTCPPort(ctx, ip, 37777, timeout) {
			addPort(37777)
			dahuaTCP = true
		}
	}()

	wg.Wait()

	if len(openPorts) == 0 {
		return nil
	}
	sort.Ints(openPorts)

	rtspInfo := rtsp554
	if rtspInfo == nil {
		rtspInfo = rtsp8554
	}

	var httpInfo *HTTPInfo
	for _, candidate := range []*HTTPInfo{http80, http443, http8080, http8000} {
		if candidate != nil {
			httpInfo = candidate
			break
		}
	}

	return &hostProbeResult{
		rtsp:      rtspInfo,
		http:      httpInfo,
		dahuaTCP:  dahuaTCP,
		openPorts: openPorts,
	}
}

func buildCameraRecord(ip, mac string, hr *hostProbeResult, onvif *ONVIFInfo, dahua *DahuaInfo, includeAll bool) (Camera, bool) {
	cam := Camera{
		IP:  ip,
		MAC: mac,
	}

	var methods []string
	isCamera := false

	macVendor, macIsCamera := lookupMACVendor(mac)
	if macVendor != "" {
		cam.MACVendor = macVendor
	}
	if macIsCamera {
		isCamera = true
		methods = appendUnique(methods, "mac_oui")
	}

	if hr != nil {
		cam.OpenPorts = hr.openPorts
		if hr.rtsp != nil {
			cam.RTSP = hr.rtsp
			cam.RTSPEnabled = true
			isCamera = true
			methods = appendUnique(methods, "rtsp")
		}
		if hr.http != nil {
			cam.HTTP = hr.http
			serverLower := strings.ToLower(hr.http.Server)
			isSOAPOnly := strings.Contains(serverLower, "gsoap")
			if !isSOAPOnly && (hr.http.StatusCode < 400 || hr.http.StatusCode == 401 || hr.http.StatusCode == 403) {
				cam.HasWebUI = true
			}
			if httpVendor := inferVendorFromHTTP(hr.http); httpVendor != "" {
				isCamera = true
				methods = appendUnique(methods, "http_signature")
			}
		}
		if hr.dahuaTCP {
			isCamera = true
			methods = appendUnique(methods, "dahua_tcp_37777")
		}
	}

	if onvif != nil {
		cam.ONVIF = onvif
		isCamera = true
		methods = appendUnique(methods, "onvif")
	}

	if dahua != nil {
		cam.Dahua = dahua
		isCamera = true
		methods = appendUnique(methods, "dahua_udp_37810")
	}

	if !isCamera {
		if !includeAll || hr == nil {
			return Camera{}, false
		}
		methods = appendUnique(methods, "open_port")
	}

	cam.DiscoveryMethods = methods
	refineCameraMetadata(&cam)
	return cam, true
}

func refineCameraMetadata(cam *Camera) {
	// Populate fields from most authoritative source to least.
	if cam.Dahua != nil {
		if cam.Vendor == "" && cam.Dahua.Vendor != "" && !strings.EqualFold(cam.Dahua.Vendor, "General") {
			cam.Vendor = cam.Dahua.Vendor
		}
		if cam.Model == "" && cam.Dahua.DeviceType != "" {
			cam.Model = cam.Dahua.DeviceType
		}
		if cam.Serial == "" && cam.Dahua.SerialNo != "" {
			cam.Serial = cam.Dahua.SerialNo
		}
		if cam.Firmware == "" && cam.Dahua.Version != "" {
			cam.Firmware = cam.Dahua.Version
		}
		if cam.Name == "" && cam.Dahua.MachineName != "" {
			cam.Name = cam.Dahua.MachineName
		}
		// Amcrest SmartHome firmware reports Vendor="General" with "00AC" in the firmware version or ASH*/AD*/IP* model codes.
		if cam.Vendor == "" {
			upperModel := strings.ToUpper(cam.Dahua.DeviceType)
			if strings.Contains(strings.ToUpper(cam.Dahua.Version), "00AC") ||
				strings.HasPrefix(upperModel, "ASH") ||
				strings.HasPrefix(upperModel, "AD") ||
				strings.HasPrefix(upperModel, "IP") {
				cam.Vendor = "Amcrest"
			}
		}
	}

	if cam.ONVIF != nil {
		if cam.Model == "" && cam.ONVIF.Hardware != "" {
			cam.Model = cam.ONVIF.Hardware
		}
		if cam.Name == "" && cam.ONVIF.Name != "" {
			cam.Name = cam.ONVIF.Name
		}
		combined := strings.ToLower(cam.ONVIF.Name + " " + cam.ONVIF.Hardware + " " + strings.Join(cam.ONVIF.Scopes, " "))
		if cam.Vendor == "" {
			switch {
			case strings.Contains(combined, "amcrest"):
				cam.Vendor = "Amcrest"
			case strings.Contains(combined, "dahua"):
				cam.Vendor = "Dahua/Amcrest"
			case strings.Contains(combined, "eufy") || strings.Contains(combined, "anker"):
				cam.Vendor = "Eufy"
			case strings.Contains(combined, "reolink"):
				cam.Vendor = "Reolink"
			case strings.Contains(combined, "hikvision"):
				cam.Vendor = "Hikvision"
			}
		}
	}

	if cam.Vendor == "" && cam.HTTP != nil {
		cam.Vendor = inferVendorFromHTTP(cam.HTTP)
	}

	if cam.Vendor == "" && cam.RTSP != nil {
		combined := strings.ToLower(cam.RTSP.Server + " " + cam.RTSP.AuthRealm)
		switch {
		case strings.Contains(combined, "amcrest"):
			cam.Vendor = "Amcrest"
		case strings.Contains(combined, "dahua"):
			cam.Vendor = "Dahua/Amcrest"
		case strings.Contains(combined, "eufy") || strings.Contains(combined, "anker"):
			cam.Vendor = "Eufy"
		}
	}

	if cam.Vendor == "" && cam.Hostname != "" {
		lowerHost := strings.ToLower(cam.Hostname)
		switch {
		case strings.Contains(lowerHost, "amcrest"):
			cam.Vendor = "Amcrest"
		case strings.Contains(lowerHost, "eufy") || strings.Contains(lowerHost, "anker") || strings.HasPrefix(lowerHost, "t84") || strings.HasPrefix(lowerHost, "t81"):
			cam.Vendor = "Eufy"
		case strings.Contains(lowerHost, "dahua"):
			cam.Vendor = "Dahua/Amcrest"
		}
	}

	if cam.Vendor == "" && cam.MACVendor != "" {
		cam.Vendor = cam.MACVendor
	}

	if cam.Vendor == "" {
		for _, m := range cam.DiscoveryMethods {
			if m == "dahua_tcp_37777" {
				cam.Vendor = "Dahua/Amcrest"
				break
			}
		}
	}

	// Build vendor-appropriate suggested RTSP URLs if RTSP is active.
	if cam.RTSP != nil {
		port := cam.RTSP.Port
		if port == 0 {
			port = 554
		}
		hostPort := net.JoinHostPort(cam.IP, strconv.Itoa(port))
		lowerVendor := strings.ToLower(cam.Vendor + " " + cam.MACVendor)
		switch {
		case strings.Contains(lowerVendor, "amcrest") || strings.Contains(lowerVendor, "dahua"):
			cam.RTSP.SuggestedURLs = appendUnique(cam.RTSP.SuggestedURLs,
				fmt.Sprintf("rtsp://%s/cam/realmonitor?channel=1&subtype=0", hostPort),
				fmt.Sprintf("rtsp://%s/cam/realmonitor?channel=1&subtype=1", hostPort),
			)
		case strings.Contains(lowerVendor, "eufy") || strings.Contains(lowerVendor, "anker"):
			cam.RTSP.SuggestedURLs = appendUnique(cam.RTSP.SuggestedURLs,
				fmt.Sprintf("rtsp://%s/live0", hostPort),
			)
		default:
			if len(cam.RTSP.SuggestedURLs) == 0 {
				cam.RTSP.SuggestedURLs = appendUnique(cam.RTSP.SuggestedURLs,
					fmt.Sprintf("rtsp://%s/", hostPort),
				)
			}
		}
	}
}

func resolveHostnames(ctx context.Context, cameras []Camera, timeout time.Duration) {
	var wg sync.WaitGroup
	for i := range cameras {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			lookupCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			names, err := net.DefaultResolver.LookupAddr(lookupCtx, cameras[idx].IP)
			if err == nil && len(names) > 0 {
				cameras[idx].Hostname = strings.TrimSuffix(names[0], ".")
			}
		}(i)
	}
	wg.Wait()
}

// expandCIDR returns the parsed prefix and all usable host IPv4 addresses within it.
func expandCIDR(cidr string) (netip.Prefix, []string, error) {
	// Allow bare IP as /32 convenience.
	if !strings.Contains(cidr, "/") {
		cidr += "/32"
	}
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, nil, fmt.Errorf("invalid CIDR %q: %w", cidr, err)
	}
	if !prefix.Addr().Is4() {
		return netip.Prefix{}, nil, fmt.Errorf("only IPv4 CIDRs are supported, got %q", cidr)
	}

	masked := prefix.Masked()
	bits := masked.Bits()
	if bits < 16 {
		return netip.Prefix{}, nil, fmt.Errorf("CIDR %q is too large (minimum prefix length /16)", cidr)
	}

	var hosts []string
	for addr := masked.Addr(); masked.Contains(addr); addr = addr.Next() {
		hosts = append(hosts, addr.String())
		if !addr.Next().IsValid() {
			break
		}
	}

	// Exclude network and broadcast addresses for subnets larger than /31.
	if bits < 31 && len(hosts) >= 2 {
		hosts = hosts[1 : len(hosts)-1]
	}

	return masked, hosts, nil
}

// DetectLocalCIDR inspects active non-loopback IPv4 interfaces and returns the first LAN CIDR.
func DetectLocalCIDR() (string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "virbr") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP.To4() == nil {
				continue
			}
			prefix, err := netip.ParsePrefix(ipNet.String())
			if err != nil {
				continue
			}
			return prefix.Masked().String(), nil
		}
	}
	return "", fmt.Errorf("no active local IPv4 interface found")
}

func appendUnique(slice []string, vals ...string) []string {
	for _, v := range vals {
		if v == "" {
			continue
		}
		found := false
		for _, existing := range slice {
			if existing == v {
				found = true
				break
			}
		}
		if !found {
			slice = append(slice, v)
		}
	}
	return slice
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
