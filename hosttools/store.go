package hosttools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Store struct {
	cachePath       string
	staleMarkerPath string
	opts            ScanOptions
	maxAge          time.Duration
	mu              sync.RWMutex
	cat             *Catalog
}

func NewStore(cachePath string, opts ...ScanOptions) *Store {
	scanOpts := DefaultScanOptions()
	if len(opts) > 0 {
		scanOpts = opts[0]
	}
	return &Store{
		cachePath:       cachePath,
		staleMarkerPath: filepath.Join(filepath.Dir(cachePath), ".host-tools-stale"),
		opts:            scanOpts,
		maxAge:          24 * time.Hour,
	}
}

func (s *Store) Get(ctx context.Context) (*Catalog, error) {
	s.mu.RLock()
	cat := s.cat
	s.mu.RUnlock()
	stale := staleMarkerExists(s.staleMarkerPath)
	if cat != nil && !stale && catalogFresh(cat, s.maxAge) {
		return cat, nil
	}
	if !stale {
		if disk, err := s.loadFreshCache(); err == nil && disk != nil {
			s.mu.Lock()
			s.cat = disk
			s.mu.Unlock()
			return disk, nil
		}
	}
	return s.Refresh(ctx)
}

func (s *Store) Refresh(ctx context.Context) (*Catalog, error) {
	cat, err := Scan(ctx, s.opts)
	if err != nil {
		return nil, err
	}
	if err := s.save(cat); err != nil {
		return nil, err
	}
	_ = os.Remove(s.staleMarkerPath)
	s.mu.Lock()
	s.cat = cat
	s.mu.Unlock()
	return cat, nil
}

func (s *Store) Status(ctx context.Context) (StatusSummary, error) {
	cat, err := s.Get(ctx)
	if err != nil {
		return StatusSummary{CachePath: s.cachePath}, err
	}
	return StatusSummary{
		Distro: cat.Distro, IsBlackArch: cat.IsBlackArch, GeneratedAt: cat.GeneratedAt,
		TotalTools: cat.TotalTools, TotalBinaries: cat.TotalBinaries,
		WordlistCount: len(cat.Wordlists), WordlistsTruncated: cat.WordlistsTruncated,
		CategoryCount: len(cat.Categories), Categories: cat.Categories,
		Capabilities: cat.Capabilities, CachePath: s.cachePath,
	}, nil
}

func staleMarkerExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func catalogFresh(cat *Catalog, maxAge time.Duration) bool {
	if cat == nil || cat.Version != CatalogVersion {
		return false
	}
	return time.Since(cat.GeneratedAt) < maxAge
}

func (s *Store) loadFreshCache() (*Catalog, error) {
	b, err := os.ReadFile(s.cachePath)
	if err != nil {
		return nil, err
	}
	var cat Catalog
	if err := json.Unmarshal(b, &cat); err != nil {
		return nil, err
	}
	if !catalogFresh(&cat, s.maxAge) {
		return nil, os.ErrNotExist
	}
	return &cat, nil
}

func (s *Store) save(cat *Catalog) error {
	if err := os.MkdirAll(filepath.Dir(s.cachePath), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.cachePath), ".host-tools-index-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.cachePath)
}
