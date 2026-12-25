package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/config"
	"github.com/aozerbe/latticeops/hosttools"
	"github.com/aozerbe/latticeops/locale"
)

func (s *Server) hostDiscoveryTools(langs ...locale.Lang) []actool.CoreTool {
	return []actool.CoreTool{s.toolSearchHostTools(langs...)}
}

func (s *Server) toolSearchHostTools(langs ...locale.Lang) actool.CoreTool {
	schema := objSchema(map[string]any{
		"query":    strParam("Keywords to match tool package, binary, description, or wordlist name/path."),
		"category": strParam("Optional BlackArch category filter such as webapp, scanner, recon, fuzzer, exploitation, cracker, networking, windows, reversing, binary, crypto, forensic, or proxy."),
		"kind": map[string]any{
			"type":        "string",
			"description": "Result kind: tools, wordlists, capabilities, or categories.",
			"enum":        []any{"tools", "wordlists", "capabilities", "categories"},
			"default":     "tools",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Maximum results to return (1-40).",
			"default":     15,
			"maximum":     40,
		},
	})
	return roTool("search_host_tools",
		"Search locally installed security tools, BlackArch categories, wordlists, and raw-socket capabilities. Use this before choosing scanner commands or wordlist paths on the host.\n"+
			"Usage:\n1) Call to check available binaries, wordlists, or capabilities before running Bash scans.\n2) Example: {\"query\":\"gobuster\",\"kind\":\"tools\",\"limit\":10}",
		schema,
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var params hosttools.QueryParams
			if len(strings.TrimSpace(string(in))) > 0 {
				if err := json.Unmarshal(in, &params); err != nil {
					return actool.Errorf("invalid search_host_tools arguments: " + err.Error()), nil
				}
			}
			store, err := s.ensureHostToolsStore()
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			cat, err := store.Get(ctx)
			if err != nil {
				return actool.Errorf("host tool index unavailable: " + err.Error()), nil
			}
			return jsonResult(hosttools.Query(cat, params))
		})
}

func (s *Server) ensureHostToolsStore() (*hosttools.Store, error) {
	if s.hostToolsStore != nil {
		return s.hostToolsStore, nil
	}
	cachePath := filepath.Join(os.TempDir(), "latticeops-host-tools-index.json")
	s.hostToolsStore = hosttools.NewStore(cachePath)
	return s.hostToolsStore, nil
}

// hostToolkitApplies reports whether this host runs an Arch/BlackArch toolkit,
// per the scanned host-tools index — the precondition for preloading toolkit
// skill guidance into pentest-executor prompts (see toolkitInjections).
// Fail-safe: any index error or an empty scan → false, so non-Arch hosts are
// never penalized with toolkit guidance.
func (s *Server) hostToolkitApplies(ctx context.Context) bool {
	store, err := s.ensureHostToolsStore()
	if err != nil {
		return false
	}
	cat, err := store.Get(ctx)
	if err != nil || cat == nil {
		return false
	}
	return cat.IsBlackArch || strings.Contains(strings.ToLower(cat.Distro), "arch")
}

// seedDetectedHostCoreTools inserts PATH-detected core tools as shell environment
// hints. Seeding is always non-destructive; the boolean controls per-tool detail
// logging for explicitly requested refreshes.
func (s *Server) seedDetectedHostCoreTools(verbose bool) (inserted, detected int, err error) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return 0, 0, nil
	}
	detectedTools := hosttools.DetectCoreTools(exec.LookPath)
	detected = len(detectedTools)
	for _, tool := range detectedTools {
		ok, seedErr := s.m.pg.SeedCustomShellTool(tool.Key, tool.Description, []string{"worker", "pentest", "retester"})
		if seedErr != nil {
			return inserted, detected, seedErr
		}
		if ok {
			inserted++
			if verbose {
				log.Printf("[host-tools] Seeded shell hint %s (%s)", tool.Key, tool.Binary)
			}
		}
	}
	return inserted, detected, nil
}

func (s *Server) seedHostCoreTools() {
	if value, ok := config.LookupEnv("DISABLE_HOST_TOOL_SEED"); ok && strings.TrimSpace(value) != "" {
		return
	}
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	inserted, detected, err := s.seedDetectedHostCoreTools(false)
	if err != nil {
		log.Printf("[host-tools] Core shell tool seeding failed: %v", err)
		return
	}
	if v, _, _ := s.m.pg.GetSetting("host_tools_seed_v1"); v != "done" {
		if err := s.m.pg.SetSetting("host_tools_seed_v1", "done"); err != nil {
			log.Printf("[host-tools] Could not mark core tool seed complete: %v", err)
			return
		}
	}
	if inserted > 0 {
		log.Printf("[host-tools] Seeded %d/%d core shell tool hints (detected on PATH)", inserted, detected)
	}
}

func (s *Server) warmHostToolsIndex() {
	store, err := s.ensureHostToolsStore()
	if err != nil {
		log.Printf("[host-tools] Index initialization failed: %v", err)
		return
	}
	cat, err := store.Get(s.ctx)
	if err != nil {
		log.Printf("[host-tools] Index scan failed: %v", err)
		return
	}
	log.Printf("[host-tools] Indexed %d tools and %d wordlists on %s", cat.TotalTools, len(cat.Wordlists), cat.Distro)
}

func (s *Server) seededShellToolCount() int {
	if s == nil || s.m == nil || s.m.pg == nil {
		return 0
	}
	var n int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM tools WHERE system=false AND kind='shell'`).Scan(&n); err != nil {
		return 0
	}
	return n
}

func (s *Server) pgHostToolsStatus(w http.ResponseWriter, r *http.Request) {
	store, err := s.ensureHostToolsStore()
	if err != nil {
		writeError(w, 500, err)
		return
	}
	status, err := store.Status(r.Context())
	if err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"distro":              status.Distro,
		"is_blackarch":        status.IsBlackArch,
		"generated_at":        status.GeneratedAt,
		"total_tools":         status.TotalTools,
		"total_binaries":      status.TotalBinaries,
		"wordlist_count":      status.WordlistCount,
		"wordlists_truncated": status.WordlistsTruncated,
		"category_count":      status.CategoryCount,
		"categories":          status.Categories,
		"capabilities":        status.Capabilities,
		"cache_path":          status.CachePath,
		"seeded_shell_tools":  s.seededShellToolCount(),
	})
}

func (s *Server) pgHostToolsRefresh(w http.ResponseWriter, r *http.Request) {
	store, err := s.ensureHostToolsStore()
	if err != nil {
		writeError(w, 500, err)
		return
	}
	seed := r.URL.Query().Get("seed") == "1" || strings.EqualFold(r.URL.Query().Get("seed"), "true")
	var body struct {
		Seed bool `json:"seed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Seed {
		seed = true
	}
	if _, err := store.Refresh(r.Context()); err != nil {
		writeError(w, 500, err)
		return
	}
	status, err := store.Status(r.Context())
	if err != nil {
		writeError(w, 500, err)
		return
	}
	newlySeeded := 0
	if seed {
		newlySeeded, _, err = s.seedDetectedHostCoreTools(true)
		if err != nil {
			writeError(w, 500, err)
			return
		}
	}
	writeJSON(w, 200, map[string]any{
		"distro":              status.Distro,
		"is_blackarch":        status.IsBlackArch,
		"generated_at":        status.GeneratedAt,
		"total_tools":         status.TotalTools,
		"total_binaries":      status.TotalBinaries,
		"wordlist_count":      status.WordlistCount,
		"wordlists_truncated": status.WordlistsTruncated,
		"category_count":      status.CategoryCount,
		"categories":          status.Categories,
		"capabilities":        status.Capabilities,
		"cache_path":          status.CachePath,
		"seeded_shell_tools":  s.seededShellToolCount(),
		"newly_seeded":        newlySeeded,
	})
}
