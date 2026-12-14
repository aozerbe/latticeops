package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/hosttools"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

func writeHostToolsCache(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	tools := []hosttools.ToolEntry{
		{Package: "ffuf", Categories: []string{"webapp", "fuzzer"}, Description: "Fast web fuzzer", Binaries: []string{"ffuf"}, Paths: []string{"/usr/bin/ffuf"}, Source: "pacman-blackarch"},
		{Package: "nmap", Categories: []string{"scanner"}, Description: "Network scanner", Binaries: []string{"nmap"}, Paths: []string{"/usr/bin/nmap"}, Source: "pacman-blackarch"},
	}
	for i := 0; i < 45; i++ {
		name := "tool" + strconv.Itoa(i)
		tools = append(tools, hosttools.ToolEntry{Package: name, Categories: []string{"recon"}, Description: "extra", Binaries: []string{name}, Source: "pacman-blackarch"})
	}
	cat := hosttools.Catalog{
		Version: hosttools.CatalogVersion, Distro: "BlackArch Linux", IsBlackArch: true, GeneratedAt: time.Now(),
		TotalTools: len(tools), TotalBinaries: len(tools), Categories: map[string]int{"webapp": 1, "scanner": 1, "recon": 45},
		Tools: tools,
		Wordlists: []hosttools.WordlistEntry{
			{Name: "common.txt", Path: "/usr/share/seclists/Discovery/Web-Content/common.txt", Category: "seclists/Discovery/Web-Content", SizeBytes: 10},
			{Name: "passwords.txt", Path: "/usr/share/seclists/Passwords/passwords.txt", Category: "seclists/Passwords", SizeBytes: 20},
		},
		Capabilities: []hosttools.CapabilityStatus{{Binary: "nmap", Path: "/usr/bin/nmap", Installed: true, Capabilities: "cap_net_raw+ep", RawSocketOK: true}},
	}
	raw, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "host-tools-index.json")
	if err := os.WriteFile(cache, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return cache
}

func newHostToolTestServer(t *testing.T) *Server {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "missing")
	opts := hosttools.ScanOptions{
		PacmanDBDir:   missing,
		WordlistRoots: []string{missing},
		OSReleasePath: missing,
		GetCapBin:     missing,
		LookPath: func(name string) (string, error) {
			switch name {
			case "ffuf":
				return "/usr/bin/ffuf", nil
			case "nmap":
				return "/usr/bin/nmap", nil
			default:
				return "", os.ErrNotExist
			}
		},
		MaxWordlists: 10,
		RootDir:      "/",
	}
	return &Server{hostToolsStore: hosttools.NewStore(writeHostToolsCache(t), opts)}
}

func callSearchHostTool(t *testing.T, s *Server, input string) map[string]any {
	t.Helper()
	tool := s.hostDiscoveryTools()[0]
	res, err := tool.Call(context.Background(), json.RawMessage(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", res.Flatten())
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("bad JSON result %q: %v", res.Flatten(), err)
	}
	return out
}

func TestSearchHostToolsExecutionModes(t *testing.T) {
	s := newHostToolTestServer(t)
	tool := s.hostDiscoveryTools()[0]
	if tool.Name() != "search_host_tools" || !tool.IsReadOnly(json.RawMessage(`{}`)) {
		t.Fatalf("tool metadata/read-only mismatch: %s", tool.Name())
	}

	tools := callSearchHostTool(t, s, `{"kind":"tools","query":"ffuf","category":"webapp"}`)
	if tools["total_matches"].(float64) != 1 || !strings.Contains(tools["tools"].([]any)[0].(map[string]any)["package"].(string), "ffuf") {
		t.Fatalf("bad tools result: %#v", tools)
	}

	categories := callSearchHostTool(t, s, `{"kind":"categories"}`)
	if categories["total_matches"].(float64) != 3 || categories["categories"].(map[string]any)["webapp"].(float64) != 1 {
		t.Fatalf("bad categories result: %#v", categories)
	}

	wordlists := callSearchHostTool(t, s, `{"kind":"wordlists","query":"web common"}`)
	if wordlists["total_matches"].(float64) != 1 || wordlists["wordlists"].([]any)[0].(map[string]any)["name"] != "common.txt" {
		t.Fatalf("bad wordlists result: %#v", wordlists)
	}

	capabilities := callSearchHostTool(t, s, `{"kind":"capabilities","query":"raw"}`)
	if capabilities["total_matches"].(float64) != 1 || capabilities["capabilities"].([]any)[0].(map[string]any)["raw_socket_ok"] != true {
		t.Fatalf("bad capabilities result: %#v", capabilities)
	}

	clamped := callSearchHostTool(t, s, `{"kind":"tools","limit":999}`)
	if clamped["returned"].(float64) != 40 || clamped["truncated"] != true {
		t.Fatalf("limit not clamped: %#v", clamped)
	}
}

func TestHostToolsHTTPStatusAndRefresh(t *testing.T) {
	s := newHostToolTestServer(t)
	rec := httptest.NewRecorder()
	s.pgHostToolsStatus(rec, httptest.NewRequest(http.MethodGet, "/api/tools/host/status", nil))
	if rec.Code != 200 {
		t.Fatalf("status code %d body %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["distro"] != "BlackArch Linux" || status["total_tools"].(float64) != 47 || status["wordlist_count"].(float64) != 2 {
		t.Fatalf("bad status body: %#v", status)
	}
	if _, ok := status["seeded_shell_tools"]; !ok {
		t.Fatal("seeded shell count missing")
	}

	rec = httptest.NewRecorder()
	s.pgHostToolsRefresh(rec, httptest.NewRequest(http.MethodPost, "/api/tools/host/refresh", strings.NewReader("")))
	if rec.Code != 200 {
		t.Fatalf("refresh code %d body %s", rec.Code, rec.Body.String())
	}
	var refreshed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	if refreshed["total_tools"].(float64) != 2 || refreshed["newly_seeded"].(float64) != 0 {
		t.Fatalf("bad refresh body: %#v", refreshed)
	}
}

func TestSeedHostCoreToolsIdempotent(t *testing.T) {
	dsn := dbtest.DSN(t)
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer pg.Close()
	binDir := t.TempDir()
	for _, name := range []string{"ffuf", "nxc", "lftp"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, key := range []string{"ffuf", "netexec"} {
		if _, err := pg.Exec(`DELETE FROM tools WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.Exec(`DELETE FROM settings WHERE key='host_tools_seed_v1'`); err != nil {
		t.Fatal(err)
	}
	s := &Server{m: &Manager{pg: pg}}
	s.seedHostCoreTools()
	row, err := pg.GetTool("ffuf")
	if err != nil || row == nil || row.Kind != "shell" || row.System {
		t.Fatalf("ffuf shell hint missing/invalid: row=%+v err=%v", row, err)
	}
	netexec, err := pg.GetTool("netexec")
	if err != nil || netexec == nil || !strings.Contains(netexec.Description, "command: nxc") {
		t.Fatalf("netexec alias hint missing/invalid: row=%+v err=%v", netexec, err)
	}
	ftpClient, err := pg.GetTool("ftp_client")
	if err != nil || ftpClient == nil || !strings.Contains(ftpClient.Description, "command: lftp") {
		t.Fatalf("ftp_client alias hint missing/invalid: row=%+v err=%v", ftpClient, err)
	}
	if v, _, _ := pg.GetSetting("host_tools_seed_v1"); v != "done" {
		t.Fatal("seed completion setting missing")
	}
	var before int
	if err := pg.QueryRow(`SELECT count(*) FROM tools WHERE system=false AND kind='shell'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	s.seedHostCoreTools()
	var after int
	if err := pg.QueryRow(`SELECT count(*) FROM tools WHERE system=false AND kind='shell'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("seed not idempotent: before=%d after=%d", before, after)
	}
	if err := os.WriteFile(filepath.Join(binDir, "vm-extra"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	original := hosttools.CoreTools
	hosttools.CoreTools = append(append([]hosttools.CoreToolSpec{}, original...), hosttools.CoreToolSpec{
		Key: "vm_extra", Binaries: []string{"vm-extra"}, Description: "test VM helper",
	})
	t.Cleanup(func() { hosttools.CoreTools = original })
	s.seedHostCoreTools()
	extra, err := pg.GetTool("vm_extra")
	if err != nil || extra == nil || extra.Kind != "shell" {
		t.Fatalf("post-marker core tool was not seeded: row=%+v err=%v", extra, err)
	}
}
