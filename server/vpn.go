package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
)

const (
	settingVPNOnlyMode          = "vpn_only_mode"
	settingVPNInterface         = "vpn_interface"
	settingVPNRequireEgressGate = "vpn_require_egress_gate"
	settingVPNExemptCIDRs       = "vpn_exempt_cidrs"

	defaultVPNInterface       = "auto"
	defaultVPNEgressTableName = "pentest_opsec"
	defaultVPNProbeURL        = "https://example.com/"
)

var (
	defaultVPNExemptCIDRs = []string{"127.0.0.0/8", "::1/128"}
	vpnInterfaceNameRe    = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,15}$`)
	vpnURLRe              = regexp.MustCompile(`(?i)\b(?:https?|socks5?)://[^\s"'<>)\]]+`)
	vpnIPv4Re             = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)
	vpnBracketIPv6Re      = regexp.MustCompile(`\[([0-9A-Fa-f:]+)\]`)
	vpnHostRe             = regexp.MustCompile(`\b[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+\b`)
)

// nonNetworkFileExts prevents local filenames in task descriptions (e.g., crackme.bin,
// main.go, config.json) from being mistaken for external DNS hostnames during VPN preflight.
var nonNetworkFileExts = map[string]bool{
	"bin": true, "elf": true, "exe": true, "dll": true, "so": true, "dylib": true,
	"py": true, "go": true, "js": true, "mjs": true, "cjs": true, "ts": true, "tsx": true, "jsx": true,
	"json": true, "yaml": true, "yml": true, "toml": true, "xml": true, "ini": true, "env": true,
	"md": true, "txt": true, "log": true, "csv": true, "pdf": true, "png": true, "jpg": true, "jpeg": true,
	"tar": true, "gz": true, "bz2": true, "xz": true, "zst": true, "zip": true, "7z": true,
	"c": true, "cc": true, "cpp": true, "h": true, "hpp": true, "rs": true, "java": true, "rb": true, "php": true,
	"sh": true, "bash": true, "zsh": true, "sql": true, "db": true, "sqlite": true, "pcap": true, "cap": true,
	"apk": true, "ipa": true, "jar": true, "war": true, "class": true, "o": true, "a": true, "out": true,
}

type vpnNetInterface struct {
	Name  string
	Flags net.Flags
	Addrs []netip.Addr
}

// Package-level probes allow deterministic unit testing without root or live TUN/WG interfaces.
var (
	vpnListInterfacesFn   = defaultVPNListInterfaces
	vpnInspectEgressFn    = defaultVPNInspectEgressGate
	vpnProbeConnectivityFn = defaultVPNProbeConnectivity
)

type VPNSettings struct {
	VPNOnlyMode          bool     `json:"vpn_only_mode"`
	VPNInterface         string   `json:"vpn_interface"`
	VPNRequireEgressGate bool     `json:"vpn_require_egress_gate"`
	VPNExemptCIDRs       []string `json:"vpn_exempt_cidrs"`
}

type VPNTunnelInfo struct {
	Name      string   `json:"name"`
	Up        bool     `json:"up"`
	Addresses []string `json:"addresses,omitempty"`
}

type VPNEgressGateStatus struct {
	EnforceMarker bool   `json:"enforce_marker"`
	SystemdState  string `json:"systemd_state"`
	NftTable      string `json:"nft_table"`
	Active        bool   `json:"active"`
}

type VPNStatus struct {
	VPNOnlyMode           bool                `json:"vpn_only_mode"`
	VPNInterface          string              `json:"vpn_interface"`
	VPNRequireEgressGate  bool                `json:"vpn_require_egress_gate"`
	VPNExemptCIDRs        []string            `json:"vpn_exempt_cidrs"`
	Ready                 bool                `json:"ready"`
	TunnelUp              bool                `json:"tunnel_up"`
	ActiveInterface       string              `json:"active_interface,omitempty"`
	Addresses             []string            `json:"addresses,omitempty"`
	AvailableTunnels      []VPNTunnelInfo     `json:"available_tunnels"`
	EgressGate            VPNEgressGateStatus `json:"egress_gate"`
	GlobalProxyConfigured bool                `json:"global_proxy_configured"`
	GlobalProxy           string              `json:"global_proxy,omitempty"`
	Error                 string              `json:"error,omitempty"`
}

type VPNVerifyResult struct {
	OK           bool      `json:"ok"`
	Ready        bool      `json:"ready"`
	ProbeRan     bool      `json:"probe_ran"`
	ProbeSuccess *bool     `json:"probe_success,omitempty"`
	ProbeError   string    `json:"probe_error,omitempty"`
	Message      string    `json:"message"`
	Error        string    `json:"error,omitempty"`
	Status       VPNStatus `json:"status"`
}

func normalizeVPNInterface(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return defaultVPNInterface, nil
	}
	if trimmed == "." || trimmed == ".." || !vpnInterfaceNameRe.MatchString(trimmed) {
		return "", fmt.Errorf("invalid vpn_interface %q: must be 'auto' or match ^[A-Za-z0-9_.:-]{1,15}$", raw)
	}
	return trimmed, nil
}

func validateAndNormalizeVPNCIDRs(raw []string) ([]string, []netip.Prefix, error) {
	out := make([]string, 0, len(raw))
	prefixes := make([]netip.Prefix, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, nil, fmt.Errorf("invalid vpn_exempt_cidrs entry: empty string")
		}
		_, ipNet, err := net.ParseCIDR(trimmed)
		if err != nil || ipNet == nil {
			return nil, nil, fmt.Errorf("invalid vpn_exempt_cidrs entry %q: must be a valid CIDR (e.g. 127.0.0.0/8)", entry)
		}
		p, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid vpn_exempt_cidrs entry %q: %w", entry, err)
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
			prefixes = append(prefixes, p)
		}
	}
	return out, prefixes, nil
}

func vpnConfigFromDB(pg *db.DB) VPNSettings {
	cfg := VPNSettings{
		VPNOnlyMode:          false,
		VPNInterface:         defaultVPNInterface,
		VPNRequireEgressGate: false,
		VPNExemptCIDRs:       append([]string(nil), defaultVPNExemptCIDRs...),
	}
	if pg == nil {
		return cfg
	}
	cfg.VPNOnlyMode = pg.GetBool(settingVPNOnlyMode, false)
	cfg.VPNRequireEgressGate = pg.GetBool(settingVPNRequireEgressGate, false)
	if rawIface, ok, err := pg.GetSetting(settingVPNInterface); err == nil && ok {
		if norm, nerr := normalizeVPNInterface(rawIface); nerr == nil {
			cfg.VPNInterface = norm
		}
	}
	if rawCIDRs, ok, err := pg.GetSetting(settingVPNExemptCIDRs); err == nil && ok {
		var parsed []string
		if json.Unmarshal([]byte(rawCIDRs), &parsed) == nil {
			if norm, _, verr := validateAndNormalizeVPNCIDRs(parsed); verr == nil {
				cfg.VPNExemptCIDRs = norm
			}
		}
	}
	return cfg
}

func (s *Server) vpnConfig() VPNSettings {
	if s == nil || s.m == nil {
		return vpnConfigFromDB(nil)
	}
	return vpnConfigFromDB(s.m.pg)
}

func (s *Server) saveVPNSettings(onlyMode *bool, iface *string, requireGate *bool, exemptCIDRs *[]string) error {
	if s == nil || s.m == nil || s.m.pg == nil {
		return fmt.Errorf("database unavailable")
	}
	var normIface string
	if iface != nil {
		var err error
		normIface, err = normalizeVPNInterface(*iface)
		if err != nil {
			return err
		}
	}
	var normCIDRs []string
	if exemptCIDRs != nil {
		var err error
		normCIDRs, _, err = validateAndNormalizeVPNCIDRs(*exemptCIDRs)
		if err != nil {
			return err
		}
	}
	if iface != nil {
		if err := s.m.pg.SetSetting(settingVPNInterface, normIface); err != nil {
			return err
		}
	}
	if exemptCIDRs != nil {
		raw, err := json.Marshal(normCIDRs)
		if err != nil {
			return err
		}
		if err := s.m.pg.SetSetting(settingVPNExemptCIDRs, string(raw)); err != nil {
			return err
		}
	}
	if requireGate != nil {
		if err := s.m.pg.SetBool(settingVPNRequireEgressGate, *requireGate); err != nil {
			return err
		}
	}
	if onlyMode != nil {
		if err := s.m.pg.SetBool(settingVPNOnlyMode, *onlyMode); err != nil {
			return err
		}
	}
	return nil
}

func isTunnelInterfaceName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"wg", "mullvad", "tun", "tap", "ppp"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func filterRoutableVPNAddrs(addrs []netip.Addr) []string {
	out := make([]string, 0, len(addrs))
	seen := map[string]bool{}
	for _, a := range addrs {
		ip := a.Unmap()
		if !ip.IsValid() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
			continue
		}
		s := ip.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func defaultVPNListInterfaces() ([]vpnNetInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]vpnNetInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		entry := vpnNetInterface{
			Name:  iface.Name,
			Flags: iface.Flags,
		}
		if addrs, err := iface.Addrs(); err == nil {
			for _, a := range addrs {
				switch v := a.(type) {
				case *net.IPNet:
					if ip, ok := netip.AddrFromSlice(v.IP); ok {
						entry.Addrs = append(entry.Addrs, ip)
					}
				case *net.IPAddr:
					if ip, ok := netip.AddrFromSlice(v.IP); ok {
						entry.Addrs = append(entry.Addrs, ip)
					}
				}
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func defaultVPNInspectEgressGate(ctx context.Context) VPNEgressGateStatus {
	st := VPNEgressGateStatus{
		SystemdState: "unavailable",
		NftTable:     "unavailable",
	}
	confDir := strings.TrimSpace(os.Getenv("PENTEST_EGRESS_CONF_DIR"))
	if confDir == "" {
		confDir = "/etc/pentest-egress"
	}
	enforcePath := filepath.Join(confDir, "enforce")
	var enforcePermDenied bool
	if _, err := os.Stat(enforcePath); err == nil {
		st.EnforceMarker = true
	} else if errors.Is(err, os.ErrPermission) {
		enforcePermDenied = true
	}

	if _, err := exec.LookPath("systemctl"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		out, err := exec.CommandContext(cctx, "systemctl", "is-active", "pentest-egress-gate.service").Output()
		cancel()
		state := strings.TrimSpace(string(out))
		switch {
		case err == nil && state == "active":
			st.SystemdState = "active"
		case state != "":
			st.SystemdState = state
		case err != nil:
			st.SystemdState = "inactive"
		}
	}

	if _, err := exec.LookPath("nft"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		out, err := exec.CommandContext(cctx, "nft", "list", "table", "inet", defaultVPNEgressTableName).CombinedOutput()
		cancel()
		lower := strings.ToLower(string(out))
		switch {
		case err == nil:
			st.NftTable = "present"
		case strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "permission denied"):
			st.NftTable = "permission_denied"
		case strings.Contains(lower, "no such file") || strings.Contains(lower, "does not exist"):
			st.NftTable = "absent"
		default:
			st.NftTable = "absent"
		}
	}

	switch {
	case st.NftTable == "present":
		st.Active = true
	case st.EnforceMarker && st.NftTable != "absent" && (st.SystemdState == "active" || st.SystemdState == "unavailable"):
		st.Active = true
	case enforcePermDenied && st.SystemdState == "active":
		st.Active = true
	default:
		st.Active = false
	}
	return st
}

func defaultVPNProbeConnectivity(ctx context.Context, probeURL string) error {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodHead, probeURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	return nil
}

func evaluateVPNStatus(ctx context.Context, cfg VPNSettings, globalProxy string) VPNStatus {
	st := VPNStatus{
		VPNOnlyMode:           cfg.VPNOnlyMode,
		VPNInterface:          cfg.VPNInterface,
		VPNRequireEgressGate:  cfg.VPNRequireEgressGate,
		VPNExemptCIDRs:        append([]string(nil), cfg.VPNExemptCIDRs...),
		AvailableTunnels:      []VPNTunnelInfo{},
		EgressGate:            vpnInspectEgressFn(ctx),
		GlobalProxyConfigured: strings.TrimSpace(globalProxy) != "",
		GlobalProxy:           maskProxyURL(globalProxy),
	}

	ifaces, err := vpnListInterfacesFn()
	if err != nil {
		st.Error = fmt.Sprintf("VPN-only work mode is active, but VPN tunnel '%s' is down (failed to inspect network interfaces: %v)", cfg.VPNInterface, err)
		return st
	}

	var matchedExact *VPNTunnelInfo
	var autoCandidates []VPNTunnelInfo
	for _, iface := range ifaces {
		up := (iface.Flags&net.FlagUp) != 0 && (iface.Flags&net.FlagLoopback) == 0
		routable := filterRoutableVPNAddrs(iface.Addrs)
		if isTunnelInterfaceName(iface.Name) {
			st.AvailableTunnels = append(st.AvailableTunnels, VPNTunnelInfo{
				Name:      iface.Name,
				Up:        up && len(routable) > 0,
				Addresses: routable,
			})
		}
		if iface.Name == cfg.VPNInterface {
			info := VPNTunnelInfo{Name: iface.Name, Up: up && len(routable) > 0, Addresses: routable}
			matchedExact = &info
		}
		if up && len(routable) > 0 && isTunnelInterfaceName(iface.Name) {
			autoCandidates = append(autoCandidates, VPNTunnelInfo{
				Name:      iface.Name,
				Up:        true,
				Addresses: routable,
			})
		}
	}

	sort.Slice(st.AvailableTunnels, func(i, j int) bool {
		if st.AvailableTunnels[i].Name == "wg0-mullvad" && st.AvailableTunnels[j].Name != "wg0-mullvad" {
			return true
		}
		if st.AvailableTunnels[j].Name == "wg0-mullvad" && st.AvailableTunnels[i].Name != "wg0-mullvad" {
			return false
		}
		return st.AvailableTunnels[i].Name < st.AvailableTunnels[j].Name
	})

	sort.Slice(autoCandidates, func(i, j int) bool {
		if autoCandidates[i].Name == "wg0-mullvad" && autoCandidates[j].Name != "wg0-mullvad" {
			return true
		}
		if autoCandidates[j].Name == "wg0-mullvad" && autoCandidates[i].Name != "wg0-mullvad" {
			return false
		}
		return autoCandidates[i].Name < autoCandidates[j].Name
	})

	if cfg.VPNInterface == "" || cfg.VPNInterface == defaultVPNInterface {
		if len(autoCandidates) > 0 {
			st.TunnelUp = true
			st.ActiveInterface = autoCandidates[0].Name
			st.Addresses = append([]string(nil), autoCandidates[0].Addresses...)
		}
	} else if matchedExact != nil && matchedExact.Up {
		st.TunnelUp = true
		st.ActiveInterface = matchedExact.Name
		st.Addresses = append([]string(nil), matchedExact.Addresses...)
	}

	st.Ready = st.TunnelUp && (!cfg.VPNRequireEgressGate || st.EgressGate.Active)
	if !st.TunnelUp {
		displayIface := cfg.VPNInterface
		if displayIface == "" {
			displayIface = defaultVPNInterface
		}
		st.Error = fmt.Sprintf("VPN-only work mode is active, but VPN tunnel '%s' is down or has no routable non-link-local IP address. Connect the VPN tunnel or disable vpn_only_mode before targeting external hosts.", displayIface)
	} else if cfg.VPNRequireEgressGate && !st.EgressGate.Active {
		st.Error = "VPN-only work mode is active, but the OS egress gate (pentest-egress-gate) is inactive while vpn_require_egress_gate is enabled. Activate pentest-egress-gate or disable vpn_require_egress_gate."
	}
	return st
}

func maskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if u.User != nil {
		u.User = url.User(u.User.Username())
	}
	return u.String()
}

func (s *Server) vpnStatus(ctx context.Context) VPNStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	var proxy string
	if s != nil && s.m != nil {
		proxy = s.m.GlobalProxy()
	}
	return evaluateVPNStatus(ctx, s.vpnConfig(), proxy)
}

func (s *Server) verifyVPN(ctx context.Context, probe bool) VPNVerifyResult {
	st := s.vpnStatus(ctx)
	res := VPNVerifyResult{
		OK:       st.Ready,
		Ready:    st.Ready,
		ProbeRan: probe,
		Status:   st,
	}
	if !st.Ready {
		res.Error = st.Error
		res.Message = st.Error
		return res
	}
	if probe {
		err := vpnProbeConnectivityFn(ctx, defaultVPNProbeURL)
		ok := err == nil
		res.ProbeSuccess = &ok
		if err != nil {
			res.OK = false
			res.ProbeError = err.Error()
			res.Error = fmt.Sprintf("VPN tunnel '%s' is up, but external probe failed: %v", st.ActiveInterface, err)
			res.Message = res.Error
			return res
		}
		res.Message = fmt.Sprintf("VPN tunnel '%s' is up and external probe succeeded", st.ActiveInterface)
		return res
	}
	res.Message = fmt.Sprintf("VPN tunnel '%s' is up (%s)", st.ActiveInterface, strings.Join(st.Addresses, ", "))
	return res
}

func (s *Server) handleVPNStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.vpnStatus(r.Context()))
}

func (s *Server) handleVPNVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Probe bool `json:"probe"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "bad json: "+locale.ErrorMessage(responseLanguage(w), err))
			return
		}
	}
	writeJSON(w, http.StatusOK, s.verifyVPN(r.Context(), req.Probe))
}

func vpnExemptPrefixes(cfg VPNSettings) []netip.Prefix {
	_, prefixes, err := validateAndNormalizeVPNCIDRs(cfg.VPNExemptCIDRs)
	if err != nil {
		return nil
	}
	return prefixes
}

func extractHostOrNet(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if strings.HasPrefix(s, "[") {
		if host, _, err := net.SplitHostPort(s); err == nil {
			return host
		}
		return strings.Trim(s, "[]")
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return host
	}
	if idx := strings.IndexByte(s, '/'); idx > 0 {
		// Preserve CIDR notation like 127.0.0.0/8, strip URL path if host/path.
		if _, err := netip.ParsePrefix(s); err == nil {
			return s
		}
		return s[:idx]
	}
	return s
}

func isVPNExemptTarget(target string, exemptPrefixes []netip.Prefix) bool {
	host := extractHostOrNet(target)
	if host == "" {
		return true
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if p, err := netip.ParsePrefix(host); err == nil {
		addr := p.Addr().Unmap()
		if addr.IsLoopback() && ((addr.Is4() && p.Bits() >= 8) || (addr.Is6() && p.Bits() == 128)) {
			return true
		}
		for _, ep := range exemptPrefixes {
			epUnmapped := netip.PrefixFrom(ep.Addr().Unmap(), ep.Bits())
			pUnmapped := netip.PrefixFrom(addr, p.Bits())
			if epUnmapped.Addr().Is4() == pUnmapped.Addr().Is4() && epUnmapped.Overlaps(pUnmapped) && epUnmapped.Bits() <= pUnmapped.Bits() {
				return true
			}
		}
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsLoopback() {
			return true
		}
		for _, ep := range exemptPrefixes {
			if ep.Contains(ip) {
				return true
			}
		}
		return false
	}
	return false
}

func isLikelyVersionOrFile(tok string) bool {
	parts := strings.Split(strings.ToLower(tok), ".")
	if len(parts) < 2 {
		return false
	}
	last := parts[len(parts)-1]
	if nonNetworkFileExts[last] {
		return true
	}
	// Reject purely numeric segments (versions like 1.2 or 2.0.1; IPv4 is matched by vpnIPv4Re).
	allDigits := true
	for _, p := range parts {
		if p == "" {
			return true
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				allDigits = false
				break
			}
		}
	}
	return allDigits
}

func extractTargetsFromText(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, u := range vpnURLRe.FindAllString(text, -1) {
		add(u)
	}
	for _, ip := range vpnIPv4Re.FindAllString(text, -1) {
		// Validate actual IPv4/CIDR so e.g. 999.1.2.3 isn't treated as IP.
		if _, err := netip.ParseAddr(ip); err == nil {
			add(ip)
		} else if _, err := netip.ParsePrefix(ip); err == nil {
			add(ip)
		}
	}
	for _, m := range vpnBracketIPv6Re.FindAllStringSubmatch(text, -1) {
		if len(m) > 1 {
			if _, err := netip.ParseAddr(m[1]); err == nil {
				add(m[1])
			}
		}
	}
	for _, h := range vpnHostRe.FindAllString(text, -1) {
		if _, err := netip.ParseAddr(h); err == nil {
			continue
		}
		if isLikelyVersionOrFile(h) {
			continue
		}
		add(h)
	}
	return out
}

func checkVPNPreflightWithConfig(ctx context.Context, cfg VPNSettings, globalProxy string, targets ...string) error {
	if !cfg.VPNOnlyMode {
		return nil
	}
	exempt := vpnExemptPrefixes(cfg)
	hasNonExempt := false
	for _, t := range targets {
		if strings.TrimSpace(t) == "" {
			continue
		}
		if !isVPNExemptTarget(t, exempt) {
			hasNonExempt = true
			break
		}
	}
	if !hasNonExempt {
		return nil
	}
	st := evaluateVPNStatus(ctx, cfg, globalProxy)
	if st.Ready {
		return nil
	}
	return errors.New(st.Error)
}

func (s *Server) checkVPNPreflightForTargets(targets ...string) error {
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode {
		return nil
	}
	var proxy string
	if s != nil && s.m != nil {
		proxy = s.m.GlobalProxy()
	}
	return checkVPNPreflightWithConfig(context.Background(), cfg, proxy, targets...)
}

func (s *Server) checkVPNPreflightForScope(kind, value string) error {
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode {
		return nil
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	v := strings.TrimSpace(value)
	switch k {
	case "root_domain", "subdomain", "ip", "cidr", "url", "":
		return s.checkVPNPreflightForTargets(v)
	case "company":
		// Company scope claims external domains/IPs; require VPN unless tunnel/gate ready.
		return s.checkVPNPreflightForTargets("company:" + v)
	case "icp", "keyword":
		return nil
	default:
		return s.checkVPNPreflightForTargets(v)
	}
}

func (s *Server) checkVPNPreflightForTaskInput(taskKind, text string, scope []db.TaskScopeInput) error {
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode {
		return nil
	}
	var targets []string
	for _, sc := range scope {
		val := strings.TrimSpace(sc.Value)
		if val == "" {
			val = strings.TrimSpace(sc.Domain)
		}
		if val == "" {
			val = strings.TrimSpace(sc.Net)
		}
		if val == "" {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(sc.Kind))
		if k == "icp" || k == "keyword" {
			continue
		}
		if k == "company" {
			targets = append(targets, "company:"+val)
		} else {
			targets = append(targets, val)
		}
	}
	targets = append(targets, extractTargetsFromText(text)...)
	return s.checkVPNPreflightForTargets(targets...)
}

func (s *Server) collectTaskTargets(t *Task) []string {
	if t == nil {
		return nil
	}
	targets := extractTargetsFromText(t.Description + " " + t.Goal)
	if s != nil && s.m != nil && s.m.Assets() != nil {
		if tid, err := strconv.ParseInt(t.ID, 10, 64); err == nil && tid > 0 {
			if rows, err := s.m.Assets().ListTaskScope(tid); err == nil {
				for _, r := range rows {
					if r.Kind == "icp" || r.Kind == "keyword" {
						continue
					}
					if r.Value != "" {
						targets = append(targets, r.Value)
					} else if r.Domain != "" {
						targets = append(targets, r.Domain)
					} else if r.Net != "" {
						targets = append(targets, r.Net)
					}
				}
			}
		}
	}
	return targets
}

func (s *Server) checkVPNPreflightForTask(t *Task) error {
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode || t == nil {
		return nil
	}
	return s.checkVPNPreflightForTargets(s.collectTaskTargets(t)...)
}

func (s *Server) checkVPNPreflightForFinding(f *db.DBFinding) error {
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode || f == nil {
		return nil
	}
	targets := extractTargetsFromText(f.Name + " " + f.Summary + " " + f.Evidence + " " + f.Report + " " + f.TaskDescription)
	if f.TaskID != nil && s != nil && s.m != nil {
		if t, ok := s.m.Task(strconv.FormatInt(*f.TaskID, 10)); ok {
			targets = append(targets, s.collectTaskTargets(t)...)
		}
	}
	return s.checkVPNPreflightForTargets(targets...)
}

// enforceVPNOnRunningTasks pauses any running non-exempt tasks when vpn_only_mode
// is enabled or tightened while the VPN tunnel/egress gate preconditions are unmet.
func (s *Server) enforceVPNOnRunningTasks() {
	if s == nil || s.m == nil || s.engine == nil {
		return
	}
	cfg := s.vpnConfig()
	if !cfg.VPNOnlyMode {
		return
	}
	st := s.vpnStatus(context.Background())
	if st.Ready {
		return
	}
	for _, t := range s.m.List() {
		lifecycle := t.lifecycleSnapshot()
		if lifecycle.Paused || lifecycle.Queued || isTerminalStatus(lifecycle.Status) {
			continue
		}
		if err := s.checkVPNPreflightForTask(t); err != nil {
			cause := agent.Causef("vpn_preflight_failed", "VPN-only work mode blocked execution", "%s", err.Error())
			_, _ = s.applyTaskControlWithCause(t, "pause", cause)
			s.engine.emitActivity(t, db.Activity{
				Worker:  "system",
				Kind:    "text",
				Summary: err.Error(),
			})
		}
	}
}

// wrapVPNTool enforces vpn_only_mode at tool execution time for network/scope/asset tools
// across workers, planners, mainagent, /chat, /master, and finding_retest runs.
func wrapVPNTool(pg *db.DB, t actool.CoreTool) actool.CoreTool {
	if pg == nil || t == nil {
		return t
	}
	if _, already := t.(*vpnGuardedTool); already {
		return t
	}
	switch t.Name() {
	case "WebFetch", "web_search", "add_task_scope", "insert_assets":
		return &vpnGuardedTool{CoreTool: t, pg: pg}
	default:
		return t
	}
}

type vpnGuardedTool struct {
	actool.CoreTool
	pg *db.DB
}

func (g *vpnGuardedTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	cfg := vpnConfigFromDB(g.pg)
	if !cfg.VPNOnlyMode {
		return g.CoreTool.Call(ctx, in, tc)
	}
	switch g.Name() {
	case "WebFetch":
		var a struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(in, &a)
		if err := checkVPNPreflightWithConfig(ctx, cfg, "", a.URL); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	case "web_search":
		if err := checkVPNPreflightWithConfig(ctx, cfg, "", "web_search.external"); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	case "add_task_scope":
		var a struct {
			Entries []struct {
				Kind   string `json:"kind"`
				Value  string `json:"value"`
				Domain string `json:"domain"`
				Net    string `json:"net"`
			} `json:"entries"`
			Kind  string `json:"kind"`
			Value string `json:"value"`
		}
		_ = json.Unmarshal(in, &a)
		var targets []string
		items := a.Entries
		if len(items) == 0 && (a.Kind != "" || a.Value != "") {
			items = append(items, struct {
				Kind   string `json:"kind"`
				Value  string `json:"value"`
				Domain string `json:"domain"`
				Net    string `json:"net"`
			}{Kind: a.Kind, Value: a.Value})
		}
		for _, it := range items {
			k := strings.ToLower(strings.TrimSpace(it.Kind))
			if k == "icp" || k == "keyword" {
				continue
			}
			val := strings.TrimSpace(it.Value)
			if val == "" {
				val = strings.TrimSpace(it.Domain)
			}
			if val == "" {
				val = strings.TrimSpace(it.Net)
			}
			if val == "" {
				continue
			}
			if k == "company" {
				targets = append(targets, "company:"+val)
			} else {
				targets = append(targets, val)
			}
		}
		if err := checkVPNPreflightWithConfig(ctx, cfg, "", targets...); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	case "insert_assets":
		var a struct {
			Assets []struct {
				Domain       string   `json:"domain"`
				IP           string   `json:"ip"`
				ServiceIP    string   `json:"service_ip"`
				URL          string   `json:"url"`
				BoundDomains []string `json:"bound_domains"`
			} `json:"assets"`
		}
		_ = json.Unmarshal(in, &a)
		var targets []string
		for _, item := range a.Assets {
			for _, cand := range []string{item.Domain, item.IP, item.ServiceIP, item.URL} {
				if strings.TrimSpace(cand) != "" {
					targets = append(targets, cand)
				}
			}
			for _, bd := range item.BoundDomains {
				if strings.TrimSpace(bd) != "" {
					targets = append(targets, bd)
				}
			}
		}
		if err := checkVPNPreflightWithConfig(ctx, cfg, "", targets...); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	}
	return g.CoreTool.Call(ctx, in, tc)
}
