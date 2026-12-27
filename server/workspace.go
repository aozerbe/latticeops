package server

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
)

// Workspace file manager — browse / view / edit / download / upload / delete the
// shared work dir (s.m.dir), where all agents write their artifacts. Every path is
// confined to the resolved work dir root (both lexical ".." traversal and symlink
// escapes — including dangling symlinks — are rejected). All routes sit behind
// requireAuth (see Handler()).

const (
	maxWorkspaceRead         = 2 << 20   // 2 MiB: files bigger than this aren't inlined for view/edit (download instead)
	maxWorkspaceUpload       = 512 << 20 // 512 MiB per upload request
	workspaceBinaryHeaderCap = 4096      // 4 KiB bounded header read for binary inspection
	workspaceHexPreviewBytes = 512       // 512 B formatted hex+ASCII preview
	workspaceStatsEntryCap   = 5000      // Cap recursive walk for context stats
)

func (s *Server) wsBaseDir() (base string, realBase string) {
	if s == nil || s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return "", ""
	}
	base = filepath.Clean(s.m.dir)
	realBase = base
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		realBase = filepath.Clean(resolved)
	}
	return base, realBase
}

func (s *Server) isWSRoot(abs string) bool {
	base, realBase := s.wsBaseDir()
	if base == "" {
		return false
	}
	c := filepath.Clean(abs)
	return c == base || c == realBase
}

func isInsideBase(base, candidate string) bool {
	base = filepath.Clean(base)
	candidate = filepath.Clean(candidate)
	return candidate == base || strings.HasPrefix(candidate, base+string(os.PathSeparator))
}

func resolveSymlinkHop(cur, realBase string) (string, bool) {
	for depth := 0; depth < 40; depth++ {
		fi, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			return cur, true
		}
		if err != nil {
			return "", false
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return cur, true
		}
		target, err := os.Readlink(cur)
		if err != nil {
			return "", false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		target = filepath.Clean(target)
		if resolved, rerr := resolveSymlinksBestEffort(target); rerr == nil {
			target = filepath.Clean(resolved)
		}
		if !isInsideBase(realBase, target) {
			return "", false
		}
		cur = target
	}
	return "", false
}

// wsResolve maps a user-supplied relative path to a resolved absolute path strictly
// INSIDE the workspace root. Both lexical traversal ("..") and symlinks (live or
// dangling, intermediate or leaf) resolving outside the workspace root are rejected.
func (s *Server) wsResolve(rel string) (string, bool) {
	base, realBase := s.wsBaseDir()
	if base == "" {
		return "", false
	}
	norm := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	norm = strings.TrimLeft(norm, "/")
	if norm == "" || norm == "." {
		return realBase, true
	}
	if strings.ContainsRune(norm, 0) {
		return "", false
	}
	cleanRel := filepath.Clean(norm)
	if cleanRel == "." {
		return realBase, true
	}
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) || filepath.IsAbs(cleanRel) {
		return "", false
	}

	cur := realBase
	parts := strings.Split(filepath.ToSlash(cleanRel), "/")
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", false
		}
		cur = filepath.Join(cur, seg)
		next, ok := resolveSymlinkHop(cur, realBase)
		if !ok || !isInsideBase(realBase, next) {
			return "", false
		}
		cur = next
	}
	if resolved, err := resolveSymlinksBestEffort(cur); err == nil {
		resolved = filepath.Clean(resolved)
		if !isInsideBase(realBase, resolved) {
			return "", false
		}
		cur = resolved
	}
	if !isInsideBase(realBase, cur) {
		return "", false
	}
	return cur, true
}

// wsRel renders an absolute path back as a workspace-relative path (forward slashes).
func (s *Server) wsRel(abs string) string {
	base, realBase := s.wsBaseDir()
	if base == "" {
		return ""
	}
	cleanAbs := filepath.Clean(abs)
	for _, root := range []string{realBase, base} {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, cleanAbs)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			if rel == "." {
				return ""
			}
			return filepath.ToSlash(rel)
		}
	}
	return ""
}

func (s *Server) taskExists(taskID string) bool {
	if s == nil || s.m == nil || strings.TrimSpace(taskID) == "" {
		return false
	}
	if _, ok := s.m.Task(taskID); ok {
		return true
	}
	if s.m.PG() != nil {
		if tid, err := strconv.ParseInt(taskID, 10, 64); err == nil && tid > 0 {
			if pt, err := s.m.PG().GetTask(tid); err == nil && pt != nil {
				return true
			}
		}
	}
	return false
}

// resolveWorkspaceContextPath validates an optional conversation workspace_path.
func (s *Server) resolveWorkspaceContextPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if s == nil || s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return strings.Trim(strings.ReplaceAll(trimmed, "\\", "/"), "/"), nil
	}
	abs, ok := s.wsResolve(trimmed)
	if !ok {
		return "", locale.Errorf("Invalid workspace_path: path escapes workspace root")
	}
	fi, err := os.Stat(abs)
	if os.IsNotExist(err) {
		rel := s.wsRel(abs)
		if tid := taskIDFromWorkspacePath(rel); tid != "" && rel == "tasks/"+tid && s.taskExists(tid) {
			if mkErr := os.MkdirAll(abs, 0o755); mkErr != nil {
				return "", mkErr
			}
			fi, err = os.Stat(abs)
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			return "", locale.Errorf("workspace_path does not exist")
		}
		return "", err
	} else if !fi.IsDir() {
		return "", locale.Errorf("workspace_path must refer to a directory")
	}
	return s.wsRel(abs), nil
}

type wsEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // unix millis
}

type wsBinarySection struct {
	Name   string `json:"name"`
	Size   uint64 `json:"size,omitempty"`
	Offset string `json:"offset,omitempty"`
	Flags  string `json:"flags,omitempty"`
}

type wsBinaryMeta struct {
	Format   string            `json:"format,omitempty"`
	Arch     string            `json:"arch,omitempty"`
	Bits     int               `json:"bits,omitempty"`
	Endian   string            `json:"endian,omitempty"`
	Entry    string            `json:"entry,omitempty"`
	Sections []wsBinarySection `json:"sections,omitempty"`
	Magic    string            `json:"magic,omitempty"`
	Notes    string            `json:"notes,omitempty"`
}

type wsStats struct {
	FileCount   int   `json:"file_count"`
	TotalBytes  int64 `json:"total_bytes"`
	BinaryCount int   `json:"binary_count"`
}

func (s *Server) listDirEntries(abs string) ([]wsEntry, error) {
	ents, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	_, realBase := s.wsBaseDir()
	out := make([]wsEntry, 0, len(ents))
	for _, e := range ents {
		child := filepath.Join(abs, e.Name())
		if e.Type()&os.ModeSymlink != 0 {
			if resolved, ok := resolveSymlinkHop(child, realBase); !ok || !isInsideBase(realBase, resolved) {
				continue // hide symlinks escaping the workspace root
			}
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		isDir := e.IsDir()
		size := info.Size()
		if e.Type()&os.ModeSymlink != 0 {
			if targetInfo, serr := os.Stat(child); serr == nil {
				isDir = targetInfo.IsDir()
				size = targetInfo.Size()
			}
		}
		out = append(out, wsEntry{
			Name:  e.Name(),
			Path:  s.wsRel(child),
			Dir:   isDir,
			Size:  size,
			MTime: info.ModTime().UnixMilli(),
		})
	}
	// Directories first, with each group sorted by name.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// GET /api/workspace/list?path=<rel>
func (s *Server) wsList(w http.ResponseWriter, r *http.Request) {
	abs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	fi, err := os.Stat(abs)
	if err != nil {
		writeErr(w, 404, "Path not found")
		return
	}
	if !fi.IsDir() {
		writeErr(w, 400, "Not a directory")
		return
	}
	out, err := s.listDirEntries(abs)
	if err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "entries": out})
}

func formatHexPreview(data []byte, limit int) string {
	if limit <= 0 || len(data) == 0 {
		return ""
	}
	if len(data) > limit {
		data = data[:limit]
	}
	var b strings.Builder
	for off := 0; off < len(data); off += 16 {
		end := off + 16
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		fmt.Fprintf(&b, "%08x: ", off)
		for i := 0; i < 16; i++ {
			if i < len(chunk) {
				fmt.Fprintf(&b, "%02x ", chunk[i])
			} else {
				b.WriteString("   ")
			}
			if i == 7 {
				b.WriteByte(' ')
			}
		}
		b.WriteString(" |")
		for _, ch := range chunk {
			if ch >= 0x20 && ch <= 0x7e {
				b.WriteByte(ch)
			} else {
				b.WriteByte('.')
			}
		}
		b.WriteByte('|')
		if end < len(data) {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func inspectBinaryHeader(hdr []byte) *wsBinaryMeta {
	if len(hdr) == 0 {
		return nil
	}
	magicLen := min(len(hdr), 16)
	meta := &wsBinaryMeta{
		Magic: strings.ToUpper(hex.EncodeToString(hdr[:magicLen])),
	}

	// 1. ELF (\x7fELF)
	if len(hdr) >= 16 && bytes.HasPrefix(hdr, []byte{0x7f, 'E', 'L', 'F'}) {
		meta.Format = "ELF"
		switch hdr[4] {
		case 1:
			meta.Bits = 32
		case 2:
			meta.Bits = 64
		}
		var bo binary.ByteOrder = binary.LittleEndian
		switch hdr[5] {
		case 1:
			meta.Endian = "little"
			bo = binary.LittleEndian
		case 2:
			meta.Endian = "big"
			bo = binary.BigEndian
		}
		if ef, err := elf.NewFile(bytes.NewReader(hdr)); err == nil {
			defer ef.Close()
			meta.Arch = elfMachineName(ef.Machine)
			if ef.Entry != 0 {
				meta.Entry = fmt.Sprintf("0x%x", ef.Entry)
			}
			meta.Notes = fmt.Sprintf("ELF %d-bit %s (%s)", meta.Bits, ef.Type.String(), ef.OSABI.String())
			for i, sec := range ef.Sections {
				if i >= 24 {
					break
				}
				if sec.Name == "" {
					continue
				}
				meta.Sections = append(meta.Sections, wsBinarySection{
					Name:   sec.Name,
					Size:   sec.Size,
					Offset: fmt.Sprintf("0x%x", sec.Offset),
					Flags:  sec.Flags.String(),
				})
			}
			return meta
		}
		// Bounded header fallback when section table offset exceeds 4 KiB.
		if len(hdr) >= 52 {
			eType := elf.Type(bo.Uint16(hdr[16:18]))
			eMachine := elf.Machine(bo.Uint16(hdr[18:20]))
			meta.Arch = elfMachineName(eMachine)
			var entry uint64
			if meta.Bits == 64 && len(hdr) >= 32 {
				entry = bo.Uint64(hdr[24:32])
			} else if meta.Bits == 32 && len(hdr) >= 28 {
				entry = uint64(bo.Uint32(hdr[24:28]))
			}
			if entry != 0 {
				meta.Entry = fmt.Sprintf("0x%x", entry)
			}
			meta.Notes = fmt.Sprintf("ELF %d-bit %s (header preview; section table beyond 4 KiB)", meta.Bits, eType.String())
		}
		return meta
	}

	// 2. PE / MZ
	if len(hdr) >= 64 && hdr[0] == 'M' && hdr[1] == 'Z' {
		peOff := int(binary.LittleEndian.Uint32(hdr[0x3c:0x40]))
		if peOff > 0 && peOff+24 <= len(hdr) && bytes.Equal(hdr[peOff:peOff+4], []byte{'P', 'E', 0, 0}) {
			meta.Format = "PE"
			meta.Endian = "little"
			if pf, err := pe.NewFile(bytes.NewReader(hdr)); err == nil {
				defer pf.Close()
				meta.Arch = peMachineName(pf.Machine)
				switch oh := pf.OptionalHeader.(type) {
				case *pe.OptionalHeader64:
					meta.Bits = 64
					if oh.AddressOfEntryPoint != 0 {
						meta.Entry = fmt.Sprintf("0x%x", oh.ImageBase+uint64(oh.AddressOfEntryPoint))
					}
				case *pe.OptionalHeader32:
					meta.Bits = 32
					if oh.AddressOfEntryPoint != 0 {
						meta.Entry = fmt.Sprintf("0x%x", uint64(oh.ImageBase)+uint64(oh.AddressOfEntryPoint))
					}
				default:
					switch pf.Machine {
					case pe.IMAGE_FILE_MACHINE_AMD64, pe.IMAGE_FILE_MACHINE_ARM64:
						meta.Bits = 64
					case pe.IMAGE_FILE_MACHINE_I386, pe.IMAGE_FILE_MACHINE_ARM, pe.IMAGE_FILE_MACHINE_ARMNT:
						meta.Bits = 32
					}
				}
				for i, sec := range pf.Sections {
					if i >= 24 {
						break
					}
					meta.Sections = append(meta.Sections, wsBinarySection{
						Name:   sec.Name,
						Size:   uint64(sec.Size),
						Offset: fmt.Sprintf("0x%x", sec.Offset),
					})
				}
				meta.Notes = fmt.Sprintf("PE %d-bit %s", meta.Bits, meta.Arch)
				return meta
			}
			coff := hdr[peOff+4:]
			machine := binary.LittleEndian.Uint16(coff[0:2])
			meta.Arch = peMachineName(machine)
			optOff := peOff + 24
			if optOff+40 <= len(hdr) {
				optMagic := binary.LittleEndian.Uint16(hdr[optOff : optOff+2])
				epRVA := binary.LittleEndian.Uint32(hdr[optOff+16 : optOff+20])
				switch optMagic {
				case 0x10b:
					meta.Bits = 32
					if epRVA != 0 {
						meta.Entry = fmt.Sprintf("0x%x", epRVA)
					}
				case 0x20b:
					meta.Bits = 64
					if epRVA != 0 {
						meta.Entry = fmt.Sprintf("0x%x", epRVA)
					}
				}
			}
			meta.Notes = "PE executable (header preview; full sections require download)"
			return meta
		}
		meta.Format = "DOS/MZ"
		meta.Endian = "little"
		return meta
	}

	// 3. Mach-O
	if len(hdr) >= 4 {
		beMagic := binary.BigEndian.Uint32(hdr[:4])
		leMagic := binary.LittleEndian.Uint32(hdr[:4])
		if beMagic == macho.MagicFat {
			if ff, err := macho.NewFatFile(bytes.NewReader(hdr)); err == nil {
				defer ff.Close()
				var arches []string
				for _, a := range ff.Arches {
					arches = append(arches, machoCPUName(a.Cpu))
				}
				meta.Format = "Mach-O Universal"
				meta.Arch = strings.Join(arches, ", ")
				meta.Notes = fmt.Sprintf("%d slice(s)", len(ff.Arches))
				return meta
			}
		}
		if beMagic == macho.Magic32 || beMagic == macho.Magic64 || leMagic == macho.Magic32 || leMagic == macho.Magic64 {
			meta.Format = "Mach-O"
			if mf, err := macho.NewFile(bytes.NewReader(hdr)); err == nil {
				defer mf.Close()
				meta.Arch = machoCPUName(mf.Cpu)
				if mf.Magic == macho.Magic64 {
					meta.Bits = 64
				} else {
					meta.Bits = 32
				}
				if mf.ByteOrder == binary.BigEndian {
					meta.Endian = "big"
				} else {
					meta.Endian = "little"
				}
				for i, sec := range mf.Sections {
					if i >= 24 {
						break
					}
					meta.Sections = append(meta.Sections, wsBinarySection{
						Name:   sec.Seg + "," + sec.Name,
						Size:   sec.Size,
						Offset: fmt.Sprintf("0x%x", sec.Offset),
					})
				}
				return meta
			}
			var bo binary.ByteOrder = binary.LittleEndian
			magicVal := leMagic
			if beMagic == macho.Magic32 || beMagic == macho.Magic64 {
				bo = binary.BigEndian
				magicVal = beMagic
				meta.Endian = "big"
			} else {
				meta.Endian = "little"
			}
			if magicVal == macho.Magic64 {
				meta.Bits = 64
			} else {
				meta.Bits = 32
			}
			if len(hdr) >= 8 {
				meta.Arch = machoCPUName(macho.Cpu(bo.Uint32(hdr[4:8])))
			}
			meta.Notes = "Mach-O binary (header preview)"
			return meta
		}
	}

	// 4. Archives & common binary formats
	switch {
	case bytes.HasPrefix(hdr, []byte{'P', 'K', 0x03, 0x04}) || bytes.HasPrefix(hdr, []byte{'P', 'K', 0x05, 0x06}):
		meta.Format = "ZIP"
		meta.Notes = "ZIP/JAR/APK archive"
	case bytes.HasPrefix(hdr, []byte{0x1f, 0x8b}):
		meta.Format = "GZIP"
		meta.Notes = "gzip compressed stream"
	case bytes.HasPrefix(hdr, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		meta.Format = "ZSTD"
		meta.Notes = "Zstandard compressed stream"
	case bytes.HasPrefix(hdr, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		meta.Format = "XZ"
	case bytes.HasPrefix(hdr, []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}):
		meta.Format = "7z"
	case len(hdr) > 262 && bytes.Equal(hdr[257:262], []byte("ustar")):
		meta.Format = "TAR"
	case bytes.HasPrefix(hdr, []byte("SQLite format 3\x00")):
		meta.Format = "SQLite"
	case bytes.HasPrefix(hdr, []byte("%PDF-")):
		meta.Format = "PDF"
	case bytes.HasPrefix(hdr, []byte{0x00, 'a', 's', 'm'}):
		meta.Format = "WASM"
		meta.Bits = 32
		meta.Endian = "little"
	default:
		meta.Format = "Binary"
		meta.Notes = "Unstructured binary or custom data blob"
	}
	return meta
}

func elfMachineName(m elf.Machine) string {
	switch m {
	case elf.EM_X86_64:
		return "x86_64"
	case elf.EM_386:
		return "x86"
	case elf.EM_AARCH64:
		return "arm64"
	case elf.EM_ARM:
		return "arm"
	case elf.EM_RISCV:
		return "riscv"
	case elf.EM_MIPS:
		return "mips"
	case elf.EM_PPC64:
		return "ppc64"
	default:
		return strings.TrimPrefix(m.String(), "EM_")
	}
}

func peMachineName(m uint16) string {
	switch m {
	case pe.IMAGE_FILE_MACHINE_AMD64:
		return "x86_64"
	case pe.IMAGE_FILE_MACHINE_I386:
		return "x86"
	case pe.IMAGE_FILE_MACHINE_ARM64:
		return "arm64"
	case pe.IMAGE_FILE_MACHINE_ARM, pe.IMAGE_FILE_MACHINE_ARMNT:
		return "arm"
	default:
		return fmt.Sprintf("0x%04x", m)
	}
}

func machoCPUName(c macho.Cpu) string {
	switch c {
	case macho.CpuAmd64:
		return "x86_64"
	case macho.Cpu386:
		return "x86"
	case macho.CpuArm64:
		return "arm64"
	case macho.CpuArm:
		return "arm"
	default:
		return strings.TrimPrefix(c.String(), "Cpu")
	}
}

func isBinarySample(sample []byte) bool {
	return bytes.IndexByte(sample, 0) >= 0 || !utf8.Valid(sample)
}

func readBoundedHeader(path string, capBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, capBytes))
}

// GET /api/workspace/read?path=<rel> — inline text for view/edit. Binary or oversize
// files return bounded binary metadata + hex_preview alongside {binary:true}/{too_large:true}.
func (s *Server) wsRead(w http.ResponseWriter, r *http.Request) {
	abs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	fi, err := os.Stat(abs)
	if err != nil {
		writeErr(w, 404, "File not found")
		return
	}
	if fi.IsDir() {
		writeErr(w, 400, "Cannot read a directory as a file")
		return
	}
	if fi.Size() > maxWorkspaceRead {
		hdr, err := readBoundedHeader(abs, workspaceBinaryHeaderCap)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"path":        s.wsRel(abs),
			"size":        fi.Size(),
			"too_large":   true,
			"binary":      true,
			"binary_meta": inspectBinaryHeader(hdr),
			"hex_preview": formatHexPreview(hdr, workspaceHexPreviewBytes),
		})
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		writeError(w, 500, err)
		return
	}
	if isBinarySample(data) {
		hdr := data
		if len(hdr) > workspaceBinaryHeaderCap {
			hdr = hdr[:workspaceBinaryHeaderCap]
		}
		writeJSON(w, 200, map[string]any{
			"path":        s.wsRel(abs),
			"size":        fi.Size(),
			"binary":      true,
			"binary_meta": inspectBinaryHeader(hdr),
			"hex_preview": formatHexPreview(hdr, workspaceHexPreviewBytes),
		})
		return
	}
	writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "size": fi.Size(), "binary": false, "content": string(data)})
}

func isLikelyBinaryFilename(name string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".elf", ".exe", ".dll", ".so", ".dylib", ".bin", ".macho",
		".o", ".a", ".lib", ".obj", ".pdb", ".wasm",
		".apk", ".ipa", ".jar", ".war", ".ear",
		".zip", ".tar", ".gz", ".tgz", ".bz2", ".xz", ".zst", ".7z", ".rar",
		".pdf", ".sqlite", ".sqlite3", ".db", ".pyc", ".pyo", ".class",
		".iso", ".img", ".qcow2", ".vmdk", ".gguf", ".onnx", ".pt", ".pth", ".safetensors",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp",
		".mp3", ".mp4", ".wav", ".avi", ".woff", ".woff2", ".ttf", ".otf", ".eot":
		return true
	default:
		return false
	}
}

// workspacePathStats collects bounded directory/file metadata without opening
// or reading file contents synchronously; single-file binary inspection stays in wsRead.
func workspacePathStats(abs string) wsStats {
	var stats wsStats
	fi, err := os.Stat(abs)
	if err != nil {
		return stats
	}
	if !fi.IsDir() {
		stats.FileCount = 1
		stats.TotalBytes = fi.Size()
		if fi.Size() > maxWorkspaceRead || isLikelyBinaryFilename(fi.Name()) {
			stats.BinaryCount = 1
		}
		return stats
	}
	visited := 0
	_ = filepath.WalkDir(abs, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d == nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		visited++
		if visited > workspaceStatsEntryCap {
			return fs.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		stats.FileCount++
		stats.TotalBytes += info.Size()
		if info.Size() > maxWorkspaceRead || isLikelyBinaryFilename(d.Name()) {
			stats.BinaryCount++
		}
		return nil
	})
	return stats
}

func pathsOverlapOrPrefix(a, b string) bool {
	a = strings.Trim(filepath.ToSlash(strings.TrimSpace(a)), "/")
	b = strings.Trim(filepath.ToSlash(strings.TrimSpace(b)), "/")
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func taskIDFromWorkspacePath(rel string) string {
	rel = strings.Trim(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	if !strings.HasPrefix(rel, "tasks/") {
		return ""
	}
	rest := strings.TrimPrefix(rel, "tasks/")
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		rest = rest[:idx]
	}
	if _, err := strconv.ParseInt(rest, 10, 64); err != nil {
		return ""
	}
	return rest
}

// GET /api/workspace/context?path=<rel>
func (s *Server) wsContext(w http.ResponseWriter, r *http.Request) {
	abs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	rel := s.wsRel(abs)
	stats := workspacePathStats(abs)

	tasksOut := []TaskDTO{}
	matchedTaskIDs := []int64{}
	seenTask := map[string]bool{}
	taskPathID := taskIDFromWorkspacePath(rel)

	var wsMeta map[int64]db.TaskWorkspaceMeta
	var archiveBlockers map[int64]int64
	if s.m != nil && s.m.PG() != nil {
		wsMeta, _ = s.m.PG().TaskWorkspaceMetaAll()
		archiveBlockers, _ = s.m.PG().TaskArchiveBlockers()
	}
	if s.m != nil {
		for _, t := range s.m.List() {
			if t == nil {
				continue
			}
			srcDir := t.SourceDir
			taskKind := t.TaskKind
			if tid, err := strconv.ParseInt(t.ID, 10, 64); err == nil {
				if meta, exists := wsMeta[tid]; exists {
					if srcDir == "" {
						srcDir = meta.SourceDir
					}
					if taskKind == "" {
						taskKind = meta.TaskKind
					}
				}
			}
			match := false
			switch {
			case rel == "":
				match = srcDir != ""
			case taskPathID != "" && t.ID == taskPathID:
				match = true
			case srcDir != "" && pathsOverlapOrPrefix(rel, srcDir):
				match = true
			}
			if !match || seenTask[t.ID] {
				continue
			}
			seenTask[t.ID] = true
			dto := taskDTO(t, s.resolvedTaskStatus(t))
			if taskKind != "" {
				dto.TaskKind = taskKind
			}
			dto.SourceDir = srcDir
			s.applyTaskPhase(&dto, t.ID)
			applyTaskArchiveBlocker(&dto, archiveBlockers)
			tasksOut = append(tasksOut, dto)
			if tid, err := strconv.ParseInt(t.ID, 10, 64); err == nil && tid > 0 {
				matchedTaskIDs = append(matchedTaskIDs, tid)
			}
		}
	}

	convsOut := []*db.Conversation{}
	if s.m != nil && s.m.PG() != nil {
		if rows, err := s.m.PG().ListConversationsByContext(matchedTaskIDs, rel); err == nil && rows != nil {
			convsOut = rows
		}
	}

	writeJSON(w, 200, map[string]any{
		"path":          rel,
		"tasks":         tasksOut,
		"conversations": convsOut,
		"stats":         stats,
	})
}

// GET /api/tasks/{id}/workspace
func (s *Server) taskWorkspace(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	sourceDir := t.SourceDir
	tid, _ := strconv.ParseInt(t.ID, 10, 64)
	if s.m != nil && s.m.PG() != nil && tid > 0 {
		if pt, err := s.m.PG().GetTask(tid); err == nil && pt != nil && pt.SourceDir != "" {
			sourceDir = pt.SourceDir
		}
	}
	workspaceRoot := sourceDir
	if workspaceRoot == "" {
		workspaceRoot = "tasks/" + t.ID
	}
	artifactsDir := "tasks/" + t.ID

	entries := []wsEntry{}
	var stats wsStats
	if abs, ok := s.wsResolve(workspaceRoot); ok {
		if workspaceRoot == artifactsDir {
			if _, err := os.Stat(abs); os.IsNotExist(err) {
				_ = os.MkdirAll(abs, 0o755)
			}
		}
		if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
			if list, lerr := s.listDirEntries(abs); lerr == nil {
				entries = list
			}
			stats = workspacePathStats(abs)
		}
	}

	artifactsEntries := entries
	artifactsStats := stats
	if artifactsDir != workspaceRoot {
		artifactsEntries = []wsEntry{}
		artifactsStats = wsStats{}
		if abs, ok := s.wsResolve(artifactsDir); ok {
			if _, err := os.Stat(abs); os.IsNotExist(err) {
				_ = os.MkdirAll(abs, 0o755)
			}
			if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
				if list, lerr := s.listDirEntries(abs); lerr == nil {
					artifactsEntries = list
				}
				artifactsStats = workspacePathStats(abs)
			}
		}
	}

	convsOut := []*db.Conversation{}
	if s.m != nil && s.m.PG() != nil {
		var taskIDs []int64
		if tid > 0 {
			taskIDs = []int64{tid}
		}
		seenConv := map[int64]bool{}
		addConvs := func(pathFilter string) {
			rows, err := s.m.PG().ListConversationsByContext(taskIDs, pathFilter)
			if err != nil {
				return
			}
			for _, row := range rows {
				if row == nil || seenConv[row.ID] {
					continue
				}
				seenConv[row.ID] = true
				convsOut = append(convsOut, row)
			}
		}
		addConvs(workspaceRoot)
		if artifactsDir != workspaceRoot {
			addConvs(artifactsDir)
		}
	}

	writeJSON(w, 200, map[string]any{
		"task_id":           t.ID,
		"workspace_root":    workspaceRoot,
		"source_dir":        sourceDir,
		"artifacts_dir":     artifactsDir,
		"entries":           entries,
		"artifacts_entries": artifactsEntries,
		"conversations":     convsOut,
		"stats":             stats,
		"artifacts_stats":   artifactsStats,
	})
}

// POST /api/workspace/write  {path, content} — create/overwrite a text file.
func (s *Server) wsWrite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, 400, err)
		return
	}
	abs, ok := s.wsResolve(req.Path)
	if !ok || s.isWSRoot(abs) {
		writeErr(w, 400, "Invalid path")
		return
	}
	if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
		writeErr(w, 400, "The target is a directory")
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		writeError(w, 500, err)
		return
	}
	if err := os.WriteFile(abs, []byte(req.Content), 0o644); err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": s.wsRel(abs)})
}

// POST /api/workspace/mkdir  {path}
func (s *Server) wsMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, 400, err)
		return
	}
	abs, ok := s.wsResolve(req.Path)
	if !ok || s.isWSRoot(abs) {
		writeErr(w, 400, "Invalid path")
		return
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": s.wsRel(abs)})
}

// DELETE /api/workspace/delete?path=<rel> — removes a file or a directory tree
// (confined to the work dir; the root itself can't be deleted).
func (s *Server) wsDelete(w http.ResponseWriter, r *http.Request) {
	abs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	if s.isWSRoot(abs) {
		writeErr(w, 400, "Cannot delete the workspace root directory")
		return
	}
	if _, err := os.Stat(abs); err != nil {
		writeErr(w, 404, "Path not found")
		return
	}
	if err := os.RemoveAll(abs); err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// GET /api/workspace/download?path=<rel> — stream a file as an attachment.
func (s *Server) wsDownload(w http.ResponseWriter, r *http.Request) {
	abs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() {
		writeErr(w, 404, "File not found")
		return
	}
	name := filepath.Base(abs)
	// RFC 5987 filename* keeps non-ASCII names intact; plain filename is the fallback.
	w.Header().Set("Content-Disposition", "attachment; filename=\""+sanitizeFilename(name)+"\"; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeFile(w, r, abs)
}

// POST /api/workspace/upload?path=<dir> — multipart form field "file" (one or more).
func (s *Server) wsUpload(w http.ResponseWriter, r *http.Request) {
	dirAbs, ok := s.wsResolve(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, 400, "Invalid path")
		return
	}
	if fi, err := os.Stat(dirAbs); err != nil || !fi.IsDir() {
		writeErr(w, 400, "Target directory not found")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkspaceUpload)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, 400, locale.Errorf("Could not parse upload or upload exceeds size limit: %w", err))
		return
	}
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		writeErr(w, 400, "Missing upload file (form field file)")
		return
	}
	saved := 0
	for _, hdr := range files {
		name := filepath.Base(hdr.Filename) // strip any path component
		if name == "" || name == "." || name == ".." {
			continue
		}
		destAbs, okd := s.wsResolve(filepath.Join(s.wsRel(dirAbs), name))
		if !okd {
			continue
		}
		if err := saveUpload(hdr, destAbs); err != nil {
			writeError(w, 500, err)
			return
		}
		saved++
	}
	writeJSON(w, 200, map[string]any{"uploaded": saved})
}

func saveUpload(hdr *multipart.FileHeader, dest string) error {
	src, err := hdr.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, src)
	return err
}

// sanitizeFilename strips characters unsafe for a Content-Disposition filename token.
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\"", "")
	name = strings.ReplaceAll(name, "\\", "")
	name = strings.ReplaceAll(name, "\n", "")
	name = strings.ReplaceAll(name, "\r", "")
	return name
}
