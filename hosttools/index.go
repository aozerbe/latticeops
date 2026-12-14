package hosttools

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type ScanOptions struct {
	PacmanDBDir    string
	WordlistRoots  []string
	OSReleasePath  string
	GetCapBin      string
	LookPath       func(string) (string, error)
	MaxWordlists   int
	RootDir        string
	ProcStatusPath string
}

func DefaultScanOptions() ScanOptions {
	return ScanOptions{
		PacmanDBDir: "/var/lib/pacman/local",
		WordlistRoots: []string{
			"/opt/exploit-intel/seclists",
			"/usr/share/seclists", "/usr/share/wordlists", "/usr/share/blackarch",
			"/usr/share/dirb/wordlists", "/usr/share/dirbuster/wordlists",
			"/usr/share/wfuzz/wordlist", "/usr/share/nmap/nselib/data",
		},
		OSReleasePath:  "/etc/os-release",
		GetCapBin:      "getcap",
		MaxWordlists:   20000,
		RootDir:        "/",
		ProcStatusPath: "/proc/self/status",
	}
}

func normalizeScanOptions(opts ScanOptions) ScanOptions {
	def := DefaultScanOptions()
	if opts.PacmanDBDir == "" {
		opts.PacmanDBDir = def.PacmanDBDir
	}
	if len(opts.WordlistRoots) == 0 {
		opts.WordlistRoots = def.WordlistRoots
	}
	if opts.OSReleasePath == "" {
		opts.OSReleasePath = def.OSReleasePath
	}
	if opts.GetCapBin == "" {
		opts.GetCapBin = def.GetCapBin
	}
	if opts.LookPath == nil {
		opts.LookPath = exec.LookPath
	}
	if opts.MaxWordlists <= 0 {
		opts.MaxWordlists = def.MaxWordlists
	}
	if opts.RootDir == "" {
		opts.RootDir = def.RootDir
	}
	if opts.ProcStatusPath == "" {
		opts.ProcStatusPath = def.ProcStatusPath
	}
	return opts
}

var standardSecurityPackages = map[string]bool{
	"nmap": true, "masscan": true, "tcpdump": true, "wireshark-cli": true,
	"gnu-netcat": true, "openbsd-netcat": true, "socat": true, "whois": true,
	"bind": true, "curl": true, "wget": true, "ripgrep": true, "jq": true,
	"proxychains-ng": true, "john": true, "hashcat": true, "hydra": true,
	"sqlmap": true, "nikto": true, "gobuster": true, "ffuf": true,
	"feroxbuster": true, "nuclei": true, "metasploit": true, "impacket": true,
	"python-impacket": true, "smbclient": true, "seclists": true, "exploitdb": true,
	"chisel": true, "chromium": true, "arp-scan": true, "hping": true,
	"bettercap": true, "ettercap": true, "naabu": true, "subfinder": true,
	"amass": true, "httpx": true, "httpx-pd": true, "dnsx": true, "whatweb": true, "wafw00f": true,
	"dalfox": true, "wpscan": true, "katana": true, "netexec": true, "evil-winrm": true,
	"avahi": true, "nbtscan": true, "fping": true, "rustscan": true, "sslscan": true,
	"net-snmp": true, "openldap": true, "netdiscover": true, "onesixtyone": true,
	"enum4linux-ng": true, "smbmap": true, "tlsx": true, "gau": true, "waybackurls": true,
	"dirsearch": true, "dirb": true, "medusa": true, "binwalk": true, "radare2": true, "mitmproxy": true,
	"responder": true, "bloodhound-python": true, "iproute2": true, "lsof": true, "dnsutils": true,
	"sshpass": true, "openssh": true, "peass": true, "pspy": true, "lftp": true, "ncftp": true, "inetutils": true,
	"semgrep": true, "arjun": true, "kiterunner": true, "wfuzz": true, "commix": true, "xsstrike": true,
	"gitleaks": true, "trufflehog": true, "trivy": true, "testssl.sh": true, "sslyze": true, "php": true,
}

func Scan(ctx context.Context, opts ScanOptions) (*Catalog, error) {
	opts = normalizeScanOptions(opts)
	distro := readDistro(opts.OSReleasePath)
	cat := &Catalog{
		Version: CatalogVersion, Distro: distro, GeneratedAt: time.Now().UTC(),
		Categories: map[string]int{}, Tools: []ToolEntry{}, Wordlists: []WordlistEntry{}, Capabilities: []CapabilityStatus{},
	}
	if st, err := os.Stat(opts.PacmanDBDir); err == nil && st.IsDir() {
		if err := scanPacman(ctx, opts, cat); err != nil {
			if !errors.Is(err, fs.ErrPermission) {
				return nil, err
			}
			scanPATHFallback(opts, cat)
		} else {
			mergeDetectedCoreTools(opts, cat)
		}
	} else {
		scanPATHFallback(opts, cat)
	}
	lowerDistro := strings.ToLower(distro)
	if strings.Contains(lowerDistro, "blackarch") {
		cat.IsBlackArch = true
	}
	cat.Wordlists, cat.WordlistsTruncated = scanWordlists(ctx, opts)
	cat.Capabilities = scanCapabilities(ctx, opts)
	attachCapabilities(cat)
	sort.Slice(cat.Tools, func(i, j int) bool { return cat.Tools[i].Package < cat.Tools[j].Package })
	binCount := 0
	cat.Categories = map[string]int{}
	for _, t := range cat.Tools {
		binCount += len(t.Binaries)
		for _, c := range t.Categories {
			if c != "" && c != "blackarch" {
				cat.Categories[c]++
			}
		}
	}
	cat.TotalTools = len(cat.Tools)
	cat.TotalBinaries = binCount
	return cat, nil
}

func readDistro(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	vals := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		vals[k] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	if vals["PRETTY_NAME"] != "" {
		return vals["PRETTY_NAME"]
	}
	if vals["NAME"] != "" {
		return vals["NAME"]
	}
	if vals["ID"] != "" {
		return vals["ID"]
	}
	return "unknown"
}

type pacmanMeta struct {
	name, desc string
	groups     []string
	files      []string
}

func parsePacmanSections(data string) map[string][]string {
	sections := map[string][]string{}
	cur := ""
	for _, raw := range strings.Split(data, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.HasPrefix(line, "%") && strings.HasSuffix(line, "%") {
			cur = line
			continue
		}
		if cur != "" && strings.TrimSpace(line) != "" {
			sections[cur] = append(sections[cur], line)
		}
	}
	return sections
}

func readPacmanPackage(dir string) (*pacmanMeta, error) {
	descRaw, err := os.ReadFile(filepath.Join(dir, "desc"))
	if err != nil {
		return nil, err
	}
	ds := parsePacmanSections(string(descRaw))
	m := &pacmanMeta{}
	if v := ds["%NAME%"]; len(v) > 0 {
		m.name = v[0]
	}
	if v := ds["%DESC%"]; len(v) > 0 {
		m.desc = strings.Join(v, " ")
	}
	m.groups = append(m.groups, ds["%GROUPS%"]...)
	if filesRaw, err := os.ReadFile(filepath.Join(dir, "files")); err == nil {
		fs := parsePacmanSections(string(filesRaw))
		m.files = append(m.files, fs["%FILES%"]...)
	}
	if m.name == "" {
		return nil, os.ErrInvalid
	}
	return m, nil
}

func hasBlackArchGroup(groups []string) bool {
	for _, g := range groups {
		if g == "blackarch" || strings.HasPrefix(g, "blackarch-") {
			return true
		}
	}
	return false
}

func scanPacman(ctx context.Context, opts ScanOptions, cat *Catalog) error {
	entries, err := os.ReadDir(opts.PacmanDBDir)
	if err != nil {
		return err
	}
	seenBlackArch := false
	for _, ent := range entries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if !ent.IsDir() {
			continue
		}
		m, err := readPacmanPackage(filepath.Join(opts.PacmanDBDir, ent.Name()))
		if err != nil {
			continue
		}
		blackarch := hasBlackArchGroup(m.groups)
		if blackarch {
			seenBlackArch = true
		}
		if !blackarch && !standardSecurityPackages[m.name] {
			continue
		}
		cats := []string{}
		seenCat := map[string]bool{}
		for _, g := range m.groups {
			if strings.HasPrefix(g, "blackarch-") {
				g = strings.TrimPrefix(g, "blackarch-")
			}
			if g == "" || g == "blackarch" || seenCat[g] {
				continue
			}
			seenCat[g] = true
			cats = append(cats, g)
		}
		source := "pacman"
		if blackarch {
			source = "pacman-blackarch"
		} else if len(cats) == 0 {
			cats = []string{"core"}
		}
		bins, paths := extractBinaryFiles(m.files, opts.RootDir)
		cat.Tools = append(cat.Tools, ToolEntry{
			Package: m.name, Categories: cats, Description: m.desc,
			Binaries: bins, Paths: paths, Source: source,
		})
	}
	if seenBlackArch {
		cat.IsBlackArch = true
	}
	return nil
}

func extractBinaryFiles(files []string, root string) ([]string, []string) {
	binSet := map[string]bool{}
	pathSet := map[string]bool{}
	for _, f := range files {
		f = strings.TrimSpace(strings.TrimPrefix(f, "/"))
		if f == "" || strings.HasSuffix(f, "/") {
			continue
		}
		var rel string
		if strings.HasPrefix(f, "usr/bin/") {
			rel = strings.TrimPrefix(f, "usr/bin/")
		} else if strings.HasPrefix(f, "usr/sbin/") {
			rel = strings.TrimPrefix(f, "usr/sbin/")
		} else {
			continue
		}
		if rel == "" || strings.Contains(rel, "/") {
			continue
		}
		binSet[rel] = true
		pathSet[filepath.Join(root, f)] = true
	}
	bins := make([]string, 0, len(binSet))
	for b := range binSet {
		bins = append(bins, b)
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(bins)
	sort.Strings(paths)
	return bins, paths
}

var fallbackCategories = map[string]string{
	"nmap": "scanner", "masscan": "scanner", "naabu": "scanner", "subfinder": "recon", "amass": "recon",
	"httpx": "webapp", "dnsx": "networking", "whatweb": "webapp", "wafw00f": "webapp", "ffuf": "fuzzer",
	"feroxbuster": "webapp", "gobuster": "webapp", "nuclei": "scanner", "nikto": "scanner", "sqlmap": "exploitation",
	"dalfox": "webapp", "wpscan": "webapp", "katana": "recon", "hydra": "cracker", "john": "cracker",
	"hashcat": "cracker", "msfconsole": "exploitation", "searchsploit": "exploitation", "netexec": "windows",
	"evil_winrm": "windows", "impacket": "windows", "smbclient": "networking", "tcpdump": "networking",
	"sshpass": "cracker", "ssh_client": "networking", "linpeas": "exploitation", "pspy": "exploitation", "netcat": "networking", "ftp_client": "networking",
	"tshark": "networking", "socat": "networking", "proxychains4": "proxy", "chisel": "proxy",
	"rustscan": "scanner", "arp_scan": "recon", "fping": "recon", "netdiscover": "recon",
	"nbtscan": "recon", "avahi_browse": "recon", "snmpwalk": "recon", "onesixtyone": "recon",
	"enum4linux_ng": "windows", "smbmap": "windows", "rpcclient": "windows", "ldapsearch": "recon",
	"sslscan": "scanner", "tlsx": "scanner", "hping3": "networking", "bettercap": "networking",
	"dumpcap": "networking", "mitmproxy": "proxy", "gau": "recon", "waybackurls": "recon",
	"dirsearch": "webapp", "medusa": "cracker", "bloodhound_python": "windows", "responder": "networking",
	"radare2": "reversing", "binwalk": "binary", "msfvenom": "exploitation",
}

func catForKey(key string) string {
	if category := fallbackCategories[key]; category != "" {
		return category
	}
	return "core"
}

func scanPATHFallback(opts ScanOptions, cat *Catalog) {
	for _, d := range DetectCoreTools(opts.LookPath) {
		cat.Tools = append(cat.Tools, ToolEntry{
			Package: d.Key, Categories: []string{catForKey(d.Key)}, Description: d.Description,
			Binaries: []string{d.Binary}, Paths: []string{d.Path}, Source: "path",
		})
	}
}

func mergeDetectedCoreTools(opts ScanOptions, cat *Catalog) {
	seenBin := map[string]bool{}
	for _, tool := range cat.Tools {
		for _, bin := range tool.Binaries {
			seenBin[strings.ToLower(bin)] = true
		}
	}
	for _, d := range DetectCoreTools(opts.LookPath) {
		binKey := strings.ToLower(d.Binary)
		if seenBin[binKey] {
			continue
		}
		seenBin[binKey] = true
		cat.Tools = append(cat.Tools, ToolEntry{
			Package: d.Key, Categories: []string{catForKey(d.Key)}, Description: d.Description,
			Binaries: []string{d.Binary}, Paths: []string{d.Path}, Source: "path",
		})
	}
}

func scanWordlists(ctx context.Context, opts ScanOptions) ([]WordlistEntry, int) {
	out := []WordlistEntry{}
	truncated := 0
	for _, root := range opts.WordlistRoots {
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		base := filepath.Base(filepath.Clean(root))
		seen := 0
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return filepath.SkipAll
			default:
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return nil
			}
			depth := 0
			if rel != "." {
				depth = len(strings.Split(filepath.ToSlash(rel), "/"))
			}
			name := d.Name()
			if d.IsDir() {
				if path != root && (strings.HasPrefix(name, ".") || name == ".git") {
					return filepath.SkipDir
				}
				if depth > 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if depth > 4 || strings.HasPrefix(name, ".") || !isWordlistName(name) {
				return nil
			}
			if seen >= opts.MaxWordlists {
				truncated++
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			dir := filepath.Dir(rel)
			category := base
			if dir != "." {
				category = filepath.ToSlash(filepath.Join(base, dir))
			}
			out = append(out, WordlistEntry{Name: name, Path: path, Category: category, SizeBytes: info.Size()})
			seen++
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, truncated
}

func isWordlistName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "rockyou") {
		return true
	}
	for _, ext := range []string{".txt", ".lst", ".dic", ".wordlist", ".gz", ".list"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

var capabilityBinaries = []string{"nmap", "masscan", "tcpdump", "arp-scan", "hping3", "dumpcap", "tshark", "bettercap", "ettercap", "naabu", "fping", "netdiscover"}

func processNoNewPrivs(statusPath string) bool {
	b, err := os.ReadFile(statusPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "NoNewPrivs:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "NoNewPrivs:")) == "1"
		}
	}
	return false
}

func scanCapabilities(ctx context.Context, opts ScanOptions) []CapabilityStatus {
	type target struct{ binary, path string }
	targets := []target{}
	seen := map[string]bool{}
	out := make([]CapabilityStatus, 0, len(capabilityBinaries))
	for _, bin := range capabilityBinaries {
		p, err := opts.LookPath(bin)
		if err != nil || p == "" {
			out = append(out, CapabilityStatus{Binary: bin})
			continue
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		out = append(out, CapabilityStatus{Binary: bin, Path: p, Installed: true})
		if !seen[p] {
			seen[p] = true
			targets = append(targets, target{binary: bin, path: p})
		}
	}
	paths := make([]string, 0, len(targets))
	for _, t := range targets {
		paths = append(paths, t.path)
	}
	if len(paths) == 0 {
		return out
	}
	getcap := opts.GetCapBin
	if !strings.Contains(getcap, string(os.PathSeparator)) {
		p, err := opts.LookPath(getcap)
		if err != nil {
			return out
		}
		getcap = p
	} else if st, err := os.Stat(getcap); err != nil || st.IsDir() {
		return out
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, getcap, paths...)
	b, err := cmd.Output()
	if err != nil && len(b) == 0 {
		return out
	}
	parsed := parseGetcapOutput(string(b))
	noNewPrivs := processNoNewPrivs(opts.ProcStatusPath)
	for i := range out {
		if caps, ok := parsed[out[i].Path]; ok {
			out[i].Capabilities = caps
			hasRaw := strings.Contains(caps, "cap_net_raw")
			out[i].RawSocketOK = hasRaw && !noNewPrivs
			if hasRaw && noNewPrivs {
				out[i].BlockedReason = "process has NoNewPrivs=1; kernel ignores file capabilities"
			}
		}
	}
	return out
}

func parseGetcapOutput(output string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		path, caps, ok := strings.Cut(line, " = ")
		if !ok {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			path, caps = fields[0], strings.Join(fields[1:], " ")
		}
		out[strings.TrimSpace(path)] = strings.TrimSpace(caps)
	}
	return out
}

func attachCapabilities(cat *Catalog) {
	for _, cs := range cat.Capabilities {
		if cs.Capabilities == "" {
			continue
		}
		caps := strings.FieldsFunc(cs.Capabilities, func(r rune) bool { return r == ',' || r == ' ' || r == '=' })
		clean := []string{}
		for _, c := range caps {
			if strings.HasPrefix(c, "cap_") {
				if base, _, ok := strings.Cut(c, "+"); ok {
					c = base
				}
				clean = append(clean, c)
			}
		}
		if len(clean) == 0 {
			clean = []string{cs.Capabilities}
		}
		for ti := range cat.Tools {
			match := false
			for _, b := range cat.Tools[ti].Binaries {
				if b == cs.Binary {
					match = true
					break
				}
			}
			if !match {
				for _, p := range cat.Tools[ti].Paths {
					if p == cs.Path || filepath.Base(p) == cs.Binary {
						match = true
						break
					}
				}
			}
			if match {
				existing := map[string]bool{}
				for _, c := range cat.Tools[ti].Capabilities {
					existing[c] = true
				}
				for _, c := range clean {
					if !existing[c] {
						cat.Tools[ti].Capabilities = append(cat.Tools[ti].Capabilities, c)
					}
				}
				sort.Strings(cat.Tools[ti].Capabilities)
			}
		}
	}
}
