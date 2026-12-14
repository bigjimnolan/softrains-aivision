package discovery

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// LoadCredentials reads a JSON credential file from disk.
func LoadCredentials(path string) (*CredentialStore, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read credentials %q: %w", path, err)
	}
	var store CredentialStore
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, fmt.Errorf("parse credentials %q: %w", path, err)
	}
	return &store, nil
}

// CredentialsFor returns an ordered, deduplicated list of credentials to try for a camera:
// exact IP match -> vendor match -> default -> unauthenticated fallback.
func (s *CredentialStore) CredentialsFor(cam Camera) []Credential {
	var list []Credential
	seen := make(map[string]struct{})
	add := func(c Credential) {
		key := c.Username + "\x00" + c.Password
		if _, ok := seen[key]; ok {
			// Merge extra URLs/paths if same user/pass appears twice.
			return
		}
		seen[key] = struct{}{}
		list = append(list, c)
	}

	if s != nil {
		if c, ok := s.Hosts[cam.IP]; ok {
			add(c)
		}
		vendorLower := strings.ToLower(cam.Vendor)
		macVendorLower := strings.ToLower(cam.MACVendor)
		for k, c := range s.Vendors {
			kl := strings.ToLower(k)
			if kl == "" {
				continue
			}
			if (vendorLower != "" && strings.Contains(vendorLower, kl)) ||
				(macVendorLower != "" && strings.Contains(macVendorLower, kl)) {
				add(c)
			}
		}
		if s.Default != nil && (s.Default.Username != "" || s.Default.Password != "") {
			add(*s.Default)
		}
	}

	// Always allow trying unauthenticated endpoints (e.g., Frigate/go2rtc or open cameras).
	add(Credential{})
	return list
}

// HostOverrides returns any explicit snapshot URLs or RTSP paths configured for this IP.
func (s *CredentialStore) HostOverrides(ip string) (snapshotURLs []string, rtspPaths []string) {
	if s == nil {
		return nil, nil
	}
	if c, ok := s.Hosts[ip]; ok {
		return c.SnapshotURLs, c.RTSPPaths
	}
	return nil, nil
}
