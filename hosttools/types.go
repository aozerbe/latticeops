package hosttools

import "time"

const CatalogVersion = 2

type ToolEntry struct {
	Package      string   `json:"package"`
	Categories   []string `json:"categories"`
	Description  string   `json:"description"`
	Binaries     []string `json:"binaries"`
	Paths        []string `json:"paths"`
	Capabilities []string `json:"capabilities,omitempty"`
	Source       string   `json:"source"` // pacman-blackarch | pacman | path
}

type WordlistEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Category  string `json:"category"`
	SizeBytes int64  `json:"size_bytes"`
}

type CapabilityStatus struct {
	Binary        string `json:"binary"`
	Path          string `json:"path"`
	Installed     bool   `json:"installed"`
	Capabilities  string `json:"capabilities"`
	RawSocketOK   bool   `json:"raw_socket_ok"`
	BlockedReason string `json:"blocked_reason,omitempty"`
}

type Catalog struct {
	Version            int                `json:"version"`
	Distro             string             `json:"distro"`
	IsBlackArch        bool               `json:"is_blackarch"`
	GeneratedAt        time.Time          `json:"generated_at"`
	TotalTools         int                `json:"total_tools"`
	TotalBinaries      int                `json:"total_binaries"`
	WordlistsTruncated int                `json:"wordlists_truncated,omitempty"`
	Categories         map[string]int     `json:"categories"`
	Tools              []ToolEntry        `json:"tools"`
	Wordlists          []WordlistEntry    `json:"wordlists"`
	Capabilities       []CapabilityStatus `json:"capabilities"`
}

type StatusSummary struct {
	Distro             string             `json:"distro"`
	IsBlackArch        bool               `json:"is_blackarch"`
	GeneratedAt        time.Time          `json:"generated_at"`
	TotalTools         int                `json:"total_tools"`
	TotalBinaries      int                `json:"total_binaries"`
	WordlistCount      int                `json:"wordlist_count"`
	WordlistsTruncated int                `json:"wordlists_truncated"`
	CategoryCount      int                `json:"category_count"`
	Categories         map[string]int     `json:"categories"`
	Capabilities       []CapabilityStatus `json:"capabilities"`
	CachePath          string             `json:"cache_path"`
}

type QueryParams struct {
	Query    string `json:"query"`
	Category string `json:"category"`
	Kind     string `json:"kind"` // tools | wordlists | capabilities | categories
	Limit    int    `json:"limit"`
}

type QueryResult struct {
	Kind               string             `json:"kind"`
	Distro             string             `json:"distro"`
	IsBlackArch        bool               `json:"is_blackarch"`
	TotalMatches       int                `json:"total_matches"`
	Returned           int                `json:"returned"`
	Truncated          bool               `json:"truncated"`
	WordlistsTruncated int                `json:"wordlists_truncated,omitempty"`
	Categories         map[string]int     `json:"categories,omitempty"`
	Tools              []ToolEntry        `json:"tools,omitempty"`
	Wordlists          []WordlistEntry    `json:"wordlists,omitempty"`
	Capabilities       []CapabilityStatus `json:"capabilities,omitempty"`
}
