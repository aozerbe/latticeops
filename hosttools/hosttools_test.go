package hosttools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func writePacmanPackage(t *testing.T, root, dirname, name, desc string, groups, files []string) {
	t.Helper()
	dir := filepath.Join(root, dirname)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var d strings.Builder
	d.WriteString("%NAME%\n" + name + "\n\n%DESC%\n" + desc + "\n\n")
	if len(groups) > 0 {
		d.WriteString("%GROUPS%\n" + strings.Join(groups, "\n") + "\n\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "desc"), []byte(d.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files"), []byte("%FILES%\n"+strings.Join(files, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func baseOpts(t *testing.T) ScanOptions {
	t.Helper()
	return ScanOptions{
		PacmanDBDir:    filepath.Join(t.TempDir(), "missing-pacman"),
		WordlistRoots:  []string{filepath.Join(t.TempDir(), "missing-wordlists")},
		OSReleasePath:  filepath.Join(t.TempDir(), "missing-os-release"),
		GetCapBin:      filepath.Join(t.TempDir(), "missing-getcap"),
		LookPath:       func(string) (string, error) { return "", os.ErrNotExist },
		MaxWordlists:   2500,
		RootDir:        "/",
		ProcStatusPath: filepath.Join(t.TempDir(), "missing-proc-status"),
	}
}

func TestScanPacmanFixture(t *testing.T) {
	tmp := t.TempDir()
	pacman := filepath.Join(tmp, "pacman")
	writePacmanPackage(t, pacman, "nmap-7.95-1", "nmap", "Network scanner", []string{"blackarch", "blackarch-scanner"}, []string{"usr/", "usr/bin/", "usr/bin/nmap", "usr/share/", "usr/share/nmap/", "usr/share/nmap/scripts"})
	writePacmanPackage(t, pacman, "ffuf-2.1-1", "ffuf", "Fast web fuzzer", []string{"blackarch-webapp", "blackarch-fuzzer"}, []string{"usr/bin/ffuf"})
	writePacmanPackage(t, pacman, "metasploit-6.4-1", "metasploit", "Exploit framework", []string{"blackarch-exploitation"}, []string{"usr/bin/msfconsole", "usr/bin/msfvenom", "usr/bin/nested/ignored"})
	writePacmanPackage(t, pacman, "tcpdump-4.99-1", "tcpdump", "Packet capture", nil, []string{"usr/sbin/tcpdump"})
	writePacmanPackage(t, pacman, "linux-6.1-1", "linux", "Kernel", nil, []string{"usr/bin/ignore-me"})
	osrelease := filepath.Join(tmp, "os-release")
	if err := os.WriteFile(osrelease, []byte("ID=arch\nPRETTY_NAME=\"BlackArch Linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := baseOpts(t)
	opts.PacmanDBDir = pacman
	opts.OSReleasePath = osrelease
	cat, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !cat.IsBlackArch || cat.Distro != "BlackArch Linux" || cat.Version != CatalogVersion {
		t.Fatalf("bad catalog identity: %+v", cat)
	}
	if cat.TotalTools != 4 || cat.TotalBinaries != 5 {
		t.Fatalf("bad totals tools=%d binaries=%d", cat.TotalTools, cat.TotalBinaries)
	}
	if cat.Categories["scanner"] != 1 || cat.Categories["webapp"] != 1 || cat.Categories["fuzzer"] != 1 || cat.Categories["exploitation"] != 1 || cat.Categories["core"] != 1 {
		t.Fatalf("bad categories: %#v", cat.Categories)
	}
	if _, bare := cat.Categories["blackarch"]; bare {
		t.Fatal("bare blackarch must not be counted")
	}
	byPkg := map[string]ToolEntry{}
	for _, tool := range cat.Tools {
		byPkg[tool.Package] = tool
	}
	if byPkg["nmap"].Source != "pacman-blackarch" || byPkg["tcpdump"].Source != "pacman" {
		t.Fatalf("bad sources: %#v %#v", byPkg["nmap"].Source, byPkg["tcpdump"].Source)
	}
	if got := strings.Join(byPkg["metasploit"].Binaries, ","); got != "msfconsole,msfvenom" {
		t.Fatalf("nested/non-binary files were not filtered: %s", got)
	}
	if len(byPkg["tcpdump"].Paths) != 1 || byPkg["tcpdump"].Paths[0] != "/usr/sbin/tcpdump" {
		t.Fatalf("bad absolute paths: %#v", byPkg["tcpdump"].Paths)
	}
	if cat.Tools[0].Package >= cat.Tools[len(cat.Tools)-1].Package {
		t.Fatal("tools are not sorted by package")
	}
}

func TestScanCapabilitiesBlockedByNoNewPrivs(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "nmap")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	getcap := filepath.Join(tmp, "getcap")
	script := "#!/bin/sh\nfor p in \"$@\"; do echo \"$p cap_net_raw+ep\"; done\n"
	if err := os.WriteFile(getcap, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := baseOpts(t)
	opts.GetCapBin = getcap
	opts.LookPath = func(name string) (string, error) {
		if name == "nmap" {
			return bin, nil
		}
		return "", os.ErrNotExist
	}
	statusPath := filepath.Join(tmp, "proc-status")
	opts.ProcStatusPath = statusPath
	findNmap := func() CapabilityStatus {
		t.Helper()
		for _, cs := range scanCapabilities(context.Background(), opts) {
			if cs.Binary == "nmap" {
				return cs
			}
		}
		t.Fatal("nmap capability row missing")
		return CapabilityStatus{}
	}

	if err := os.WriteFile(statusPath, []byte("Name:\ttest\nNoNewPrivs:\t1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs := findNmap()
	if cs.RawSocketOK || cs.BlockedReason == "" {
		t.Fatalf("NoNewPrivs=1 should block raw-socket capabilities: %+v", cs)
	}

	if err := os.WriteFile(statusPath, []byte("Name:\ttest\nNoNewPrivs:\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs = findNmap()
	if !cs.RawSocketOK || cs.BlockedReason != "" {
		t.Fatalf("NoNewPrivs=0 should permit raw-socket capabilities: %+v", cs)
	}
}

func TestQueryMultiToolAndMultiCapabilityFallback(t *testing.T) {
	cat := &Catalog{Tools: []ToolEntry{
		{Package: "nmap", Categories: []string{"scanner"}, Description: "Network scanner", Binaries: []string{"nmap"}},
		{Package: "naabu", Categories: []string{"scanner"}, Description: "Port discovery", Binaries: []string{"naabu"}},
		{Package: "rustscan", Categories: []string{"scanner"}, Description: "Fast TCP scanner", Binaries: []string{"rustscan"}},
		{Package: "ffuf", Categories: []string{"webapp", "fuzzer"}, Description: "Fast web fuzzer", Binaries: []string{"ffuf"}},
		{Package: "zffuf-helper", Categories: []string{"webapp"}, Description: "helper", Binaries: []string{"zffuf-helper"}},
	}, Capabilities: []CapabilityStatus{
		{Binary: "arp-scan", Path: "/usr/bin/arp-scan", Installed: true, Capabilities: "cap_net_raw+ep"},
		{Binary: "fping", Path: "/usr/bin/fping", Installed: true, Capabilities: "cap_net_raw+ep"},
		{Binary: "nmap", Path: "/usr/bin/nmap", Installed: true, Capabilities: "cap_net_raw+ep"},
	}}
	packages := func(res QueryResult) []string {
		out := []string{}
		for _, tool := range res.Tools {
			out = append(out, tool.Package)
		}
		return out
	}
	for _, query := range []string{"nmap naabu rustscan", "nmap,naabu"} {
		res := Query(cat, QueryParams{Kind: "tools", Query: query, Limit: 10})
		got := strings.Join(packages(res), ",")
		if query == "nmap naabu rustscan" {
			if res.TotalMatches != 3 || !strings.Contains(got, "nmap") || !strings.Contains(got, "naabu") || !strings.Contains(got, "rustscan") {
				t.Fatalf("multi-tool OR fallback failed for %q: %+v", query, res)
			}
		} else if res.TotalMatches != 2 || !strings.Contains(got, "nmap") || !strings.Contains(got, "naabu") {
			t.Fatalf("comma-separated multi-tool fallback failed: %+v", res)
		}
	}
	res := Query(cat, QueryParams{Kind: "capabilities", Query: "arp-scan fping nmap", Limit: 10})
	if res.TotalMatches != 3 {
		t.Fatalf("multi-capability OR fallback failed: %+v", res)
	}
	seen := map[string]bool{}
	for _, cs := range res.Capabilities {
		seen[cs.Binary] = true
	}
	for _, want := range []string{"arp-scan", "fping", "nmap"} {
		if !seen[want] {
			t.Fatalf("missing capability %s in %+v", want, res.Capabilities)
		}
	}
	res = Query(cat, QueryParams{Kind: "tools", Query: "web fuzzer", Limit: 10})
	if res.TotalMatches != 1 || res.Tools[0].Package != "ffuf" {
		t.Fatalf("strict AND match should remain exact: %+v", res)
	}
	res = Query(cat, QueryParams{Kind: "tools", Query: "nonexistent1 nonexistent2", Limit: 10})
	if res.TotalMatches != 0 {
		t.Fatalf("nonexistent tokens should not match: %+v", res)
	}
}

func TestScanPacmanMergesCoreToolsOnPATH(t *testing.T) {
	tmp := t.TempDir()
	pacman := filepath.Join(tmp, "pacman")
	writePacmanPackage(t, pacman, "nmap-7.95-1", "nmap", "Network scanner", []string{"blackarch-scanner"}, []string{"usr/bin/nmap"})
	opts := baseOpts(t)
	opts.PacmanDBDir = pacman
	opts.LookPath = func(name string) (string, error) {
		switch name {
		case "nbtscan":
			return "/usr/bin/nbtscan", nil
		case "avahi-browse":
			return "/usr/bin/avahi-browse", nil
		}
		return "", os.ErrNotExist
	}
	cat, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	byPkg := map[string]ToolEntry{}
	for _, tool := range cat.Tools {
		byPkg[tool.Package] = tool
	}
	if cat.TotalTools != 3 {
		t.Fatalf("PATH-detected core tools were not merged: %+v", cat.Tools)
	}
	for _, key := range []string{"nbtscan", "avahi_browse"} {
		tool, ok := byPkg[key]
		if !ok || tool.Source != "path" || len(tool.Binaries) != 1 {
			t.Fatalf("missing merged tool %s: %+v", key, cat.Tools)
		}
	}
	if byPkg["nbtscan"].Categories[0] != "recon" || byPkg["avahi_browse"].Categories[0] != "recon" {
		t.Fatalf("bad merged categories: %+v %+v", byPkg["nbtscan"], byPkg["avahi_browse"])
	}
}

func TestScanNonArchPATHFallback(t *testing.T) {
	opts := baseOpts(t)
	opts.LookPath = func(name string) (string, error) {
		if name == "nxc" {
			return "/usr/bin/nxc", nil
		}
		if name == "ffuf" {
			return "/usr/bin/ffuf", nil
		}
		if name == "nc" {
			return "/usr/bin/nc", nil
		}
		return "", os.ErrNotExist
	}
	cat, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if cat.IsBlackArch || cat.TotalTools != 3 {
		t.Fatalf("bad fallback catalog: %+v", cat)
	}
	byPkg := map[string]ToolEntry{}
	for _, tool := range cat.Tools {
		byPkg[tool.Package] = tool
		if tool.Source != "path" {
			t.Fatalf("wrong source: %+v", tool)
		}
	}
	if byPkg["netcat"].Binaries[0] != "nc" || byPkg["netcat"].Categories[0] != "networking" {
		t.Fatalf("bad netcat alias/category fallback: %+v", byPkg["netcat"])
	}
	if byPkg["netexec"].Binaries[0] != "nxc" || !strings.Contains(byPkg["netexec"].Description, "command: nxc") {
		t.Fatalf("alias was not preserved cleanly: %+v", byPkg["netexec"])
	}
}

func TestScanWordlistsDepthCapAndCategories(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "seclists")
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("top.txt")
	write("Discovery/Web-Content/common.txt")
	write("Discovery/Web-Content/raft-medium.txt")
	write("d1/d2/d3/depth4.lst")
	write("d1/d2/d3/d4/too-deep.txt")
	write(".hidden/hidden.txt")
	write("Passwords/rockyou2024")
	write("Passwords/not-a-wordlist.bin")
	opts := baseOpts(t)
	opts.WordlistRoots = []string{root}
	cat, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]WordlistEntry{}
	for _, w := range cat.Wordlists {
		got[w.Name] = w
	}
	for _, name := range []string{"top.txt", "common.txt", "raft-medium.txt", "depth4.lst", "rockyou2024"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("missing wordlist %s in %#v", name, got)
		}
	}
	for _, name := range []string{"too-deep.txt", "hidden.txt", "not-a-wordlist.bin"} {
		if _, ok := got[name]; ok {
			t.Fatalf("unexpected wordlist %s", name)
		}
	}
	if got["common.txt"].Category != "seclists/Discovery/Web-Content" {
		t.Fatalf("bad category: %+v", got["common.txt"])
	}
	for i := 1; i < len(cat.Wordlists); i++ {
		if cat.Wordlists[i-1].Path > cat.Wordlists[i].Path {
			t.Fatal("wordlists not sorted by path")
		}
	}

	small := filepath.Join(tmp, "small")
	if err := os.MkdirAll(small, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"b.txt", "a.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(small, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	late := filepath.Join(tmp, "late")
	if err := os.MkdirAll(filepath.Join(late, "Passwords"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(late, "Passwords", "rockyou.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts.WordlistRoots = []string{small, late}
	opts.MaxWordlists = 2
	cat, err = Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Wordlists) != 3 || cat.WordlistsTruncated != 1 {
		t.Fatalf("per-root cap/truncation wrong: lists=%d truncated=%d", len(cat.Wordlists), cat.WordlistsTruncated)
	}
}

func TestQueryWordlistMultiTokenFallback(t *testing.T) {
	cat := &Catalog{WordlistsTruncated: 2, Wordlists: []WordlistEntry{
		{Name: "10k-most-common.txt", Path: "/usr/share/seclists/Passwords/Common-Credentials/10k-most-common.txt", Category: "seclists/Passwords/Common-Credentials"},
		{Name: "common.txt", Path: "/usr/share/dirb/wordlists/common.txt", Category: "dirb/wordlists"},
	}}
	res := Query(cat, QueryParams{Kind: "wordlists", Query: "passwords missing-token", Limit: 10})
	if res.TotalMatches != 1 || res.Wordlists[0].Name != "10k-most-common.txt" {
		t.Fatalf("wordlist OR fallback failed: %+v", res)
	}
	if res.WordlistsTruncated != 2 {
		t.Fatalf("wordlist truncation count not surfaced: %+v", res)
	}
}

func TestScanCapabilitiesAndAttach(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "usr", "bin", "nmap")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	getcap := filepath.Join(tmp, "getcap")
	script := "#!/bin/sh\nfor p in \"$@\"; do case \"$p\" in *nmap) echo \"$p cap_net_raw,cap_net_admin+eip\";; *tcpdump) echo \"$p = cap_net_raw+ep\";; esac; done\n"
	if err := os.WriteFile(getcap, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pacman := filepath.Join(tmp, "pacman")
	writePacmanPackage(t, pacman, "nmap-7.95-1", "nmap", "Network scanner", []string{"blackarch-scanner"}, []string{"usr/bin/nmap"})
	opts := baseOpts(t)
	opts.PacmanDBDir = pacman
	opts.RootDir = tmp
	opts.GetCapBin = getcap
	opts.LookPath = func(name string) (string, error) {
		if name == "nmap" {
			return bin, nil
		}
		if name == "getcap" {
			return getcap, nil
		}
		return "", os.ErrNotExist
	}
	cat, err := Scan(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Capabilities) != len(capabilityBinaries) {
		t.Fatalf("expected status rows for all probe binaries: %+v", cat.Capabilities)
	}
	cs := cat.Capabilities[0]
	if cs.Binary != "nmap" || !cs.Installed || !cs.RawSocketOK || !strings.Contains(cs.Capabilities, "cap_net_raw") {
		t.Fatalf("bad capability status: %+v", cs)
	}
	if cat.Capabilities[1].Binary != "masscan" || cat.Capabilities[1].Installed {
		t.Fatalf("missing binary status incorrect: %+v", cat.Capabilities[1])
	}
	var nmapTool *ToolEntry
	for i := range cat.Tools {
		if cat.Tools[i].Package == "nmap" {
			nmapTool = &cat.Tools[i]
		}
	}
	if nmapTool == nil || len(nmapTool.Capabilities) == 0 {
		t.Fatalf("capabilities not attached to tool entry: %+v", cat.Tools)
	}
}

func TestParseGetcapOutputFormats(t *testing.T) {
	parsed := parseGetcapOutput("/usr/bin/nmap cap_net_raw,cap_net_admin+eip\n/usr/bin/tcpdump = cap_net_raw+ep\n")
	if parsed["/usr/bin/nmap"] != "cap_net_raw,cap_net_admin+eip" || parsed["/usr/bin/tcpdump"] != "cap_net_raw+ep" {
		t.Fatalf("bad parse: %#v", parsed)
	}
}

func TestQueryToolsScoringCategoryAndLimits(t *testing.T) {
	cat := &Catalog{Distro: "BlackArch", IsBlackArch: true, Tools: []ToolEntry{
		{Package: "ffuf", Categories: []string{"webapp", "fuzzer"}, Description: "Fast web fuzzer", Binaries: []string{"ffuf"}},
		{Package: "nuclei", Categories: []string{"scanner"}, Description: "Template scanner", Binaries: []string{"nuclei"}},
		{Package: "zffuf-helper", Categories: []string{"webapp"}, Description: "helper", Binaries: []string{"zffuf-helper"}},
	}}
	res := Query(cat, QueryParams{Kind: "tools", Query: "ffuf", Category: "blackarch-webapp", Limit: 10})
	if res.TotalMatches != 2 || res.Tools[0].Package != "ffuf" {
		b, _ := json.Marshal(res)
		t.Fatalf("bad scoring/filtering: %s", b)
	}
	res = Query(cat, QueryParams{Kind: "tools", Limit: 999})
	if res.Returned != 3 || res.Truncated {
		t.Fatalf("limit clamp wrong: %+v", res)
	}
	for i := 1; i <= 40; i++ {
		cat.Tools = append(cat.Tools, ToolEntry{Package: strings.Repeat("x", 2) + string(rune('a'+i%26)), Binaries: []string{"same"}})
	}
	res = Query(cat, QueryParams{Limit: 999})
	if res.Returned != 40 || !res.Truncated {
		t.Fatalf("limit not clamped to 40: %+v", res)
	}
	res = Query(cat, QueryParams{Kind: "", Query: "not-present"})
	if res.Kind != "tools" || res.TotalMatches != 0 {
		t.Fatalf("bad default kind: %+v", res)
	}
}

func TestQueryWordlistsCapabilitiesCategories(t *testing.T) {
	cat := &Catalog{
		Categories: map[string]int{"webapp": 3, "scanner": 2},
		Wordlists: []WordlistEntry{
			{Name: "common.txt", Path: "/usr/share/seclists/Discovery/Web-Content/common.txt", Category: "seclists/Discovery/Web-Content"},
			{Name: "passwords.txt", Path: "/x/passwords.txt", Category: "x"},
		},
		Capabilities: []CapabilityStatus{{Binary: "nmap", Path: "/usr/bin/nmap", Installed: true, Capabilities: "cap_net_raw+ep", RawSocketOK: true}},
	}
	res := Query(cat, QueryParams{Kind: "wordlists", Query: "web common", Limit: 1})
	if res.TotalMatches != 1 || res.Wordlists[0].Name != "common.txt" {
		t.Fatalf("bad wordlist query: %+v", res)
	}
	res = Query(cat, QueryParams{Kind: "capabilities", Query: "raw"})
	if res.TotalMatches != 1 || res.Capabilities[0].Binary != "nmap" {
		t.Fatalf("bad capability query: %+v", res)
	}
	res = Query(cat, QueryParams{Kind: "categories"})
	if res.TotalMatches != 2 || res.Categories["webapp"] != 3 {
		t.Fatalf("bad categories query: %+v", res)
	}
}

func TestStandardSecurityPackagesRecognizeFootholdTools(t *testing.T) {
	for _, pkg := range []string{"sshpass", "openssh", "peass", "pspy", "gnu-netcat", "openbsd-netcat", "lftp", "ncftp", "inetutils"} {
		if !standardSecurityPackages[pkg] {
			t.Fatalf("standard package %q is not recognized as security tooling", pkg)
		}
	}
}

func TestCoreToolsKeysAndDetectAlias(t *testing.T) {
	re := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for _, spec := range CoreTools {
		if !re.MatchString(spec.Key) {
			t.Fatalf("invalid key %q", spec.Key)
		}
		if len(spec.Binaries) == 0 || spec.Description == "" {
			t.Fatalf("incomplete spec %+v", spec)
		}
	}
	keys := map[string]bool{}
	for _, spec := range CoreTools {
		keys[spec.Key] = true
	}
	for _, want := range []string{"netcat", "sshpass", "ssh_client", "linpeas", "pspy", "ftp_client"} {
		if !keys[want] {
			t.Fatalf("VM foothold tool %q missing from CoreTools", want)
		}
	}
	detected := DetectCoreTools(func(name string) (string, error) {
		switch name {
		case "proxychains":
			return "/bin/proxychains", nil
		case "ssh":
			return "/bin/ssh", nil
		case "nc":
			return "/bin/nc", nil
		case "lftp":
			return "/bin/lftp", nil
		}
		return "", os.ErrNotExist
	})
	if len(detected) != 4 {
		t.Fatalf("unexpected detection count: %+v", detected)
	}
	byKey := map[string]DetectedCoreTool{}
	for _, tool := range detected {
		byKey[tool.Key] = tool
	}
	if byKey["proxychains4"].Binary != "proxychains" || !strings.Contains(byKey["proxychains4"].Description, "command: proxychains") {
		t.Fatalf("bad proxychains alias detection: %+v", detected)
	}
	if byKey["ssh_client"].Binary != "ssh" || !strings.Contains(byKey["ssh_client"].Description, "command: ssh") {
		t.Fatalf("bad ssh client alias detection: %+v", detected)
	}
	if byKey["netcat"].Binary != "nc" || !strings.Contains(byKey["netcat"].Description, "command: nc") {
		t.Fatalf("bad netcat fallback detection: %+v", detected)
	}
	if byKey["ftp_client"].Binary != "lftp" || !strings.Contains(byKey["ftp_client"].Description, "command: lftp") {
		t.Fatalf("bad FTP client alias detection: %+v", detected)
	}
}

func TestStoreDiskCacheAndStaleInvalidation(t *testing.T) {
	tmp := t.TempDir()
	cache := filepath.Join(tmp, "host-tools-index.json")
	opts := baseOpts(t)
	found := true
	opts.LookPath = func(name string) (string, error) {
		if found && name == "ffuf" {
			return "/bin/ffuf", nil
		}
		return "", os.ErrNotExist
	}
	store := NewStore(cache, opts)
	first, err := store.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.TotalTools != 1 {
		t.Fatalf("unexpected first scan: %+v", first)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("cache not written: %v", err)
	}

	found = false
	freshStore := NewStore(cache, opts)
	cached, err := freshStore.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cached.TotalTools != 1 {
		t.Fatalf("disk cache not reused: %+v", cached)
	}

	if err := os.WriteFile(filepath.Join(tmp, ".host-tools-stale"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshed, err := freshStore.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.TotalTools != 0 {
		t.Fatalf("stale marker did not invalidate cache: %+v", refreshed)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".host-tools-stale")); !os.IsNotExist(err) {
		t.Fatal("stale marker not removed")
	}

	// Expired cache must refresh rather than trust disk.
	first.GeneratedAt = time.Now().Add(-48 * time.Hour)
	raw, _ := json.Marshal(first)
	if err := os.WriteFile(cache, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	expiredStore := NewStore(cache, opts)
	cat, err := expiredStore.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cat.TotalTools != 0 {
		t.Fatalf("expired disk cache reused: %+v", cat)
	}
}

func TestDetectCoreToolsPrefersHttpxPD(t *testing.T) {
	detected := DetectCoreTools(func(bin string) (string, error) {
		switch bin {
		case "httpx", "httpx-pd", "semgrep":
			return "/usr/bin/" + bin, nil
		default:
			return "", os.ErrNotExist
		}
	})
	byKey := map[string]DetectedCoreTool{}
	for _, d := range detected {
		byKey[d.Key] = d
	}
	httpxTool, ok := byKey["httpx"]
	if !ok {
		t.Fatal("httpx tool not detected")
	}
	if httpxTool.Binary != "httpx-pd" {
		t.Fatalf("httpx binary = %q, want httpx-pd", httpxTool.Binary)
	}
	if !strings.Contains(httpxTool.Description, "(command: httpx-pd)") {
		t.Fatalf("httpx description missing command hint: %q", httpxTool.Description)
	}
	if _, ok := byKey["semgrep"]; !ok {
		t.Fatal("semgrep tool not detected")
	}
}
