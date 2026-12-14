package discovery

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	dahuaMulticastAddr = "239.255.255.251:37810"
	dahuaBroadcastAddr = "255.255.255.255:37810"
	dahuaPort          = 37810
)

// discoverDahua sends Dahua/Amcrest DHIP UDP discovery packets (port 37810) and returns device info keyed by IP.
func discoverDahua(ctx context.Context, timeout time.Duration) (map[string]*DahuaInfo, error) {
	results := make(map[string]*DahuaInfo)
	var mu sync.Mutex

	packet := buildDHIPDiscoverPacket()

	sendConn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return results, err
	}
	defer sendConn.Close()

	// Also attempt to listen on the Dahua multicast group, since some firmwares reply to multicast 37810.
	var mcastConn *net.UDPConn
	if mcastAddr, err := net.ResolveUDPAddr("udp4", dahuaMulticastAddr); err == nil {
		if c, err := net.ListenMulticastUDP("udp4", nil, mcastAddr); err == nil {
			mcastConn = c
			defer mcastConn.Close()
		}
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	sendProbes := func() {
		if dst, err := net.ResolveUDPAddr("udp4", dahuaMulticastAddr); err == nil {
			_, _ = sendConn.WriteTo(packet, dst)
		}
		if dst, err := net.ResolveUDPAddr("udp4", dahuaBroadcastAddr); err == nil {
			_, _ = sendConn.WriteTo(packet, dst)
		}
	}

	sendProbes()
	go func() {
		select {
		case <-time.After(200 * time.Millisecond):
			sendProbes()
		case <-ctx.Done():
		}
	}()

	readLoop := func(c net.PacketConn) {
		_ = c.SetReadDeadline(deadline)
		buf := make([]byte, 8192)
		for {
			n, addr, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			udpAddr, ok := addr.(*net.UDPAddr)
			if !ok {
				continue
			}
			info, reportedIP := parseDHIPResponse(buf[:n])
			if info == nil {
				continue
			}
			ip := udpAddr.IP.String()
			if reportedIP != "" {
				ip = reportedIP
			}
			mu.Lock()
			if _, exists := results[ip]; !exists {
				results[ip] = info
			}
			mu.Unlock()
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		readLoop(sendConn)
	}()

	if mcastConn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			readLoop(mcastConn)
		}()
	}

	wg.Wait()
	return results, nil
}

func buildDHIPDiscoverPacket() []byte {
	payload := []byte(`{"method":"DHDiscover.search","params":{"mac":"","uni":1}}`)
	hdr := make([]byte, 32)
	binary.LittleEndian.PutUint32(hdr[0:4], 32)
	copy(hdr[4:8], "DHIP")
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(len(payload)))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(len(payload)))
	return append(hdr, payload...)
}

type dhipResponse struct {
	Method string `json:"method"`
	MAC    string `json:"mac"`
	Params struct {
		DeviceInfo struct {
			DeviceType  string `json:"DeviceType"`
			Vendor      string `json:"Vendor"`
			SerialNo    string `json:"SerialNo"`
			Version     string `json:"Version"`
			MachineName string `json:"MachineName"`
			HttpPort    int    `json:"HttpPort"`
			Port        int    `json:"Port"`
			IPv4Address struct {
				IPAddress string `json:"IPAddress"`
			} `json:"IPv4Address"`
		} `json:"deviceInfo"`
	} `json:"params"`
}

func parseDHIPResponse(data []byte) (*DahuaInfo, string) {
	if len(data) <= 32 {
		return nil, ""
	}
	if !bytes.Equal(data[4:8], []byte("DHIP")) {
		return nil, ""
	}
	jsonPart := bytes.TrimRight(data[32:], "\x00\r\n ")
	if len(jsonPart) == 0 || jsonPart[0] != '{' {
		return nil, ""
	}

	var resp dhipResponse
	if err := json.Unmarshal(jsonPart, &resp); err != nil {
		return nil, ""
	}
	// Ignore our own echoed search request.
	if strings.EqualFold(resp.Method, "DHDiscover.search") {
		return nil, ""
	}

	di := resp.Params.DeviceInfo
	if di.DeviceType == "" && di.SerialNo == "" && di.Vendor == "" && di.IPv4Address.IPAddress == "" {
		return nil, ""
	}

	info := &DahuaInfo{
		DeviceType:  di.DeviceType,
		Vendor:      di.Vendor,
		SerialNo:    di.SerialNo,
		Version:     di.Version,
		MachineName: di.MachineName,
		HTTPPort:    di.HttpPort,
		TCPPort:     di.Port,
		MAC:         strings.ToLower(resp.MAC),
	}
	return info, di.IPv4Address.IPAddress
}

// probeTCPPort checks whether ip:port accepts a TCP connection.
func probeTCPPort(ctx context.Context, ip string, port int, timeout time.Duration) bool {
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, itoa(port)))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}
