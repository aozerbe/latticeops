package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

func newWorkspaceTestServer(t *testing.T) (*Server, *Manager) {
	t.Helper()
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	s := newAdmissionTestServer(m, nil)
	s.jwtKey = []byte("ws-test-jwt-signing-key-32bytes!!")
	t.Cleanup(func() { _ = s.Close() })
	return s, m
}

func makeFakeELF64Header(size int, entry uint64) []byte {
	buf := make([]byte, size)
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = 2 // 64-bit
	buf[5] = 1 // little endian
	buf[6] = 1 // EI_VERSION
	binary.LittleEndian.PutUint16(buf[16:18], 3)    // ET_DYN
	binary.LittleEndian.PutUint16(buf[18:20], 0x3e) // EM_X86_64
	binary.LittleEndian.PutUint32(buf[20:24], 1)    // EV_CURRENT
	binary.LittleEndian.PutUint64(buf[24:32], entry)
	binary.LittleEndian.PutUint64(buf[40:48], uint64(size+4096)) // shoff past 4 KiB
	binary.LittleEndian.PutUint16(buf[52:54], 64)
	return buf
}

func makeFakePE64Header(size int, epRVA uint32) []byte {
	buf := make([]byte, size)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], 0x80)
	copy(buf[0x80:0x84], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(buf[0x84:0x86], 0x8664) // AMD64
	binary.LittleEndian.PutUint16(buf[0x94:0x96], 240)    // SizeOfOptionalHeader (PE32+)
	binary.LittleEndian.PutUint16(buf[0x98:0x9a], 0x20b)  // PE32+
	binary.LittleEndian.PutUint32(buf[0xa8:0xac], epRVA)
	return buf
}

func makeFakeMachO64Header(size int) []byte {
	buf := make([]byte, size)
	binary.LittleEndian.PutUint32(buf[0:4], 0xfeedfacf) // MH_MAGIC_64 LE
	binary.LittleEndian.PutUint32(buf[4:8], 0x0100000c) // CPU_TYPE_ARM64
	return buf
}

func TestWorkspaceEvalSymlinksConfinement(t *testing.T) {
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOP_SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideSub := filepath.Join(outsideDir, "sub")
	if err := os.MkdirAll(outsideSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSub, "hidden.txt"), []byte("HIDDEN"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(workDir, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(workDir, "inside", "safe.txt")
	if err := os.WriteFile(insideFile, []byte("OK"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(workDir, "escape-file.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(workDir, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "nonexistent-dangling"), filepath.Join(workDir, "escape-dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("safe.txt", filepath.Join(workDir, "inside", "rel-link.txt")); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: &Manager{dir: workDir}}

	for _, bad := range []string{
		"../secret.txt",
		"/../../etc/passwd",
		"inside/../../outside",
		"escape-file.txt",
		"escape-dir/sub/hidden.txt",
		"escape-dir/newdir/newfile.txt",
		"escape-dangling",
		"escape-dangling/leaf.txt",
	} {
		if got, ok := s.wsResolve(bad); ok {
			t.Fatalf("wsResolve(%q) should reject escape, got %q", bad, got)
		}
	}

	if got, ok := s.wsResolve("inside/safe.txt"); !ok || !strings.HasSuffix(got, filepath.Join("inside", "safe.txt")) {
		t.Fatalf("wsResolve valid file failed: ok=%v got=%q", ok, got)
	}
	if got, ok := s.wsResolve("inside/rel-link.txt"); !ok || !strings.HasSuffix(got, filepath.Join("inside", "safe.txt")) {
		t.Fatalf("wsResolve internal relative symlink failed: ok=%v got=%q", ok, got)
	}

	// Verify wsWrite refuses writing through an escaping symlink directory even for a non-existent leaf.
	req := httptest.NewRequest(http.MethodPost, "/api/workspace/write", strings.NewReader(`{"path":"escape-dir/pwned.txt","content":"x"}`))
	rec := httptest.NewRecorder()
	s.wsWrite(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlink write escape, got %d (%s)", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatalf("symlink write escape created file outside workspace!")
	}
}

func TestWorkspaceReadLargeBinaryInspection(t *testing.T) {
	workDir := t.TempDir()
	s := &Server{m: &Manager{dir: workDir}}

	oversize := maxWorkspaceRead + 8192
	if err := os.WriteFile(filepath.Join(workDir, "firmware.elf"), makeFakeELF64Header(oversize, 0x401234), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "agent.exe"), makeFakePE64Header(oversize, 0x2050), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "tool.macho"), makeFakeMachO64Header(oversize), 0o644); err != nil {
		t.Fatal(err)
	}
	smallELF := makeFakeELF64Header(256, 0x1000)
	if err := os.WriteFile(filepath.Join(workDir, "small.bin"), smallELF, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "notes.txt"), []byte("hello workspace"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path   string
		format string
		arch   string
		bits   int
		endian string
		entry  string
	}{
		{path: "firmware.elf", format: "ELF", arch: "x86_64", bits: 64, endian: "little", entry: "0x401234"},
		{path: "agent.exe", format: "PE", arch: "x86_64", bits: 64, endian: "little", entry: "0x2050"},
		{path: "tool.macho", format: "Mach-O", arch: "arm64", bits: 64, endian: "little"},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("wsRead(%s) status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		var body struct {
			TooLarge   bool          `json:"too_large"`
			Binary     bool          `json:"binary"`
			Size       int64         `json:"size"`
			HexPreview string        `json:"hex_preview"`
			BinaryMeta *wsBinaryMeta `json:"binary_meta"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		if !body.TooLarge || !body.Binary || body.Size != int64(oversize) {
			t.Fatalf("%s unexpected flags/size: %+v", tc.path, body)
		}
		if body.BinaryMeta == nil || body.BinaryMeta.Format != tc.format || body.BinaryMeta.Arch != tc.arch || body.BinaryMeta.Bits != tc.bits || body.BinaryMeta.Endian != tc.endian {
			t.Fatalf("%s binary_meta mismatch: got %+v", tc.path, body.BinaryMeta)
		}
		if tc.entry != "" && body.BinaryMeta.Entry != tc.entry {
			t.Fatalf("%s entry mismatch: got %q want %q", tc.path, body.BinaryMeta.Entry, tc.entry)
		}
		if !strings.Contains(body.HexPreview, "00000000:") {
			t.Fatalf("%s missing hex_preview: %q", tc.path, body.HexPreview)
		}
	}

	// Small binary still returns binary_meta + hex_preview without too_large.
	rec := httptest.NewRecorder()
	s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path=small.bin", nil))
	var smallResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &smallResp)
	if smallResp["binary"] != true || smallResp["too_large"] != nil || smallResp["binary_meta"] == nil || smallResp["hex_preview"] == nil {
		t.Fatalf("unexpected small binary response: %#v", smallResp)
	}

	// Normal UTF-8 text returns content cleanly.
	rec = httptest.NewRecorder()
	s.wsRead(rec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path=notes.txt", nil))
	var txtResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &txtResp)
	if txtResp["binary"] != false || txtResp["content"] != "hello workspace" {
		t.Fatalf("unexpected text response: %#v", txtResp)
	}
}

func TestWorkspaceContextAndTaskWorkspace(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	srcRel := "bins/fw"
	srcAbs := filepath.Join(m.dir, srcRel)
	if err := os.MkdirAll(srcAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAbs, "README.md"), []byte("# firmware notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAbs, "router.elf"), makeFakeELF64Header(512, 0x400080), 0o644); err != nil {
		t.Fatal(err)
	}

	task, err := m.CreateTaskWithOptions("Reverse firmware", "Inspect router binary", db.TaskCreateOptions{
		TaskKind:  db.TaskKindReverseEngineering,
		SourceDir: srcRel,
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}

	// Create linked chat conversation via POST /api/conversations handler.
	convReq := httptest.NewRequest(http.MethodPost, "/api/conversations",
		strings.NewReader(`{"agent_key":"auto","title":"RE session","context_task_id":`+task.ID+`,"workspace_path":"bins/fw"}`))
	convRec := httptest.NewRecorder()
	s.pgCreateConversation(convRec, convReq)
	if convRec.Code != http.StatusOK {
		t.Fatalf("pgCreateConversation status=%d body=%s", convRec.Code, convRec.Body.String())
	}

	// Create linked master session via POST /api/master/sessions handler.
	masterReq := httptest.NewRequest(http.MethodPost, "/api/master/sessions",
		strings.NewReader(`{"title":"Master RE","context_task_id":`+task.ID+`,"workspace_path":"bins/fw"}`))
	masterRec := httptest.NewRecorder()
	s.masterCreateSession(masterRec, masterReq)
	if masterRec.Code != http.StatusCreated {
		t.Fatalf("masterCreateSession status=%d body=%s", masterRec.Code, masterRec.Body.String())
	}

	// Test GET /api/workspace/context?path=bins/fw
	ctxRec := httptest.NewRecorder()
	s.wsContext(ctxRec, httptest.NewRequest(http.MethodGet, "/api/workspace/context?path=bins/fw", nil))
	if ctxRec.Code != http.StatusOK {
		t.Fatalf("wsContext status=%d body=%s", ctxRec.Code, ctxRec.Body.String())
	}
	var ctxResp struct {
		Path          string            `json:"path"`
		Tasks         []TaskDTO         `json:"tasks"`
		Conversations []db.Conversation `json:"conversations"`
		Stats         wsStats           `json:"stats"`
	}
	if err := json.Unmarshal(ctxRec.Body.Bytes(), &ctxResp); err != nil {
		t.Fatal(err)
	}
	if ctxResp.Path != "bins/fw" {
		t.Fatalf("expected path bins/fw, got %q", ctxResp.Path)
	}
	if len(ctxResp.Tasks) != 1 || ctxResp.Tasks[0].ID != task.ID || ctxResp.Tasks[0].TaskKind != db.TaskKindReverseEngineering || ctxResp.Tasks[0].SourceDir != "bins/fw" {
		t.Fatalf("unexpected context tasks: %+v", ctxResp.Tasks)
	}
	if len(ctxResp.Conversations) != 2 {
		t.Fatalf("expected 2 linked conversations, got %d (%+v)", len(ctxResp.Conversations), ctxResp.Conversations)
	}
	if ctxResp.Stats.FileCount != 2 || ctxResp.Stats.BinaryCount != 1 || ctxResp.Stats.TotalBytes != 512+int64(len("# firmware notes")) {
		t.Fatalf("unexpected workspace stats: %+v", ctxResp.Stats)
	}

	// Test GET /api/tasks/{id}/workspace
	twReq := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/workspace", nil)
	twReq.SetPathValue("id", task.ID)
	twRec := httptest.NewRecorder()
	s.taskWorkspace(twRec, twReq)
	if twRec.Code != http.StatusOK {
		t.Fatalf("taskWorkspace status=%d body=%s", twRec.Code, twRec.Body.String())
	}
	var twResp struct {
		TaskID        string            `json:"task_id"`
		WorkspaceRoot string            `json:"workspace_root"`
		SourceDir     string            `json:"source_dir"`
		Entries       []wsEntry         `json:"entries"`
		Conversations []db.Conversation `json:"conversations"`
		Stats         wsStats           `json:"stats"`
	}
	if err := json.Unmarshal(twRec.Body.Bytes(), &twResp); err != nil {
		t.Fatal(err)
	}
	if twResp.TaskID != task.ID || twResp.WorkspaceRoot != "bins/fw" || twResp.SourceDir != "bins/fw" {
		t.Fatalf("unexpected task workspace header: %+v", twResp)
	}
	if len(twResp.Entries) != 2 || len(twResp.Conversations) != 2 || twResp.Stats.FileCount != 2 {
		t.Fatalf("unexpected task workspace body: %+v", twResp)
	}
}

func TestConversationsWorkspacePathPersistence(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	sub := filepath.Join(m.dir, "audit-src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	// Invalid path traversal must fail 400.
	badRec := httptest.NewRecorder()
	s.pgCreateConversation(badRec, httptest.NewRequest(http.MethodPost, "/api/conversations",
		strings.NewReader(`{"agent_key":"auto","workspace_path":"../etc"}`)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for escaping workspace_path, got %d", badRec.Code)
	}

	// Valid workspace_path persists and is returned on GET /api/conversations.
	goodRec := httptest.NewRecorder()
	s.pgCreateConversation(goodRec, httptest.NewRequest(http.MethodPost, "/api/conversations",
		strings.NewReader(`{"agent_key":"auto","title":"Source audit","workspace_path":"audit-src"}`)))
	if goodRec.Code != http.StatusOK {
		t.Fatalf("create conversation status=%d body=%s", goodRec.Code, goodRec.Body.String())
	}
	var created db.Conversation
	_ = json.Unmarshal(goodRec.Body.Bytes(), &created)
	if created.WorkspacePath != "audit-src" {
		t.Fatalf("expected WorkspacePath=audit-src, got %q", created.WorkspacePath)
	}

	listRec := httptest.NewRecorder()
	s.pgListConversations(listRec, httptest.NewRequest(http.MethodGet, "/api/conversations", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list conversations status=%d", listRec.Code)
	}
	if !strings.Contains(listRec.Body.String(), `"workspace_path":"audit-src"`) {
		t.Fatalf("GET /api/conversations missing persisted workspace_path: %s", listRec.Body.String())
	}
}

func TestMasterSessionWorkspacePathAndVPNGate(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	wsDir := filepath.Join(m.dir, "master-ctx")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	createRec := httptest.NewRecorder()
	s.masterCreateSession(createRec, httptest.NewRequest(http.MethodPost, "/api/master/sessions",
		strings.NewReader(`{"title":"Workspace Master","workspace_path":"master-ctx"}`)))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("masterCreateSession status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var sess db.MasterSession
	_ = json.Unmarshal(createRec.Body.Bytes(), &sess)
	if sess.WorkspacePath != "master-ctx" {
		t.Fatalf("expected WorkspacePath=master-ctx, got %q", sess.WorkspacePath)
	}

	listRec := httptest.NewRecorder()
	s.masterListSessions(listRec, httptest.NewRequest(http.MethodGet, "/api/master/sessions", nil))
	if !strings.Contains(listRec.Body.String(), `"workspace_path":"master-ctx"`) {
		t.Fatalf("masterListSessions missing workspace_path: %s", listRec.Body.String())
	}

	// Enable VPN-only mode with tunnel down -> master message targeting external URL must fail closed (409).
	mockVPNProbes(t, []vpnNetInterface{
		{Name: "eth0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("192.168.1.10")}},
	}, VPNEgressGateStatus{}, nil)
	if err := m.pg.SetBool(settingVPNOnlyMode, true); err != nil {
		t.Fatal(err)
	}

	msgReq := httptest.NewRequest(http.MethodPost, "/api/master/sessions/1/messages",
		bytes.NewBufferString(`{"content":"Scan https://target.example.com for admin endpoints"}`))
	msgReq.SetPathValue("id", strconv.FormatInt(sess.ID, 10))
	msgRec := httptest.NewRecorder()
	s.masterSendMessage(msgRec, msgReq)
	if msgRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict from VPN gate on master message, got %d (%s)", msgRec.Code, msgRec.Body.String())
	}
}

func TestDeleteTaskFilesPreservesSharedSourceDir(t *testing.T) {
	_, m := newWorkspaceTestServer(t)

	sharedDir := filepath.Join(m.dir, "shared", "firmware")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sharedBlob := filepath.Join(sharedDir, "image.bin")
	if err := os.WriteFile(sharedBlob, []byte("KEEP_ME"), 0o644); err != nil {
		t.Fatal(err)
	}

	task, err := m.CreateTaskWithOptions("Audit shared firmware", "Inspect image.bin", db.TaskCreateOptions{
		TaskKind:  db.TaskKindReverseEngineering,
		SourceDir: "shared/firmware",
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}

	taskArtifactDir := filepath.Join(m.dir, "tasks", task.ID)
	if err := os.MkdirAll(taskArtifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskArtifact := filepath.Join(taskArtifactDir, "notes.txt")
	if err := os.WriteFile(taskArtifact, []byte("REMOVE_ME"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := m.DeleteTask(task.ID, DeleteTaskOptions{DeleteFiles: true})
	if err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if !res.FilesDeleted {
		t.Fatalf("expected FilesDeleted=true, got %+v", res)
	}
	if _, err := os.Stat(taskArtifact); !os.IsNotExist(err) {
		t.Fatalf("expected task artifact dir to be deleted, stat err=%v", err)
	}
	data, err := os.ReadFile(sharedBlob)
	if err != nil || string(data) != "KEEP_ME" {
		t.Fatalf("shared source_dir artifact was modified or deleted: data=%q err=%v", string(data), err)
	}
}

func TestAutoWorkspaceTaskDirForUnexecutedTasks(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	// 1. Creating a task immediately creates <dataDir>/tasks/<id>.
	task, err := m.CreateTaskWithOptions("Unexecuted task", "Check auto workspace", db.TaskCreateOptions{
		TaskKind: db.TaskKindReverseEngineering,
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{DeleteFiles: true}) })

	taskDir := filepath.Join(m.dir, "tasks", task.ID)
	if fi, err := os.Stat(taskDir); err != nil || !fi.IsDir() {
		t.Fatalf("expected tasks/%s dir to be auto-created at task creation, err=%v", task.ID, err)
	}

	// 2. Even if tasks/<id> was absent on disk (e.g. legacy unexecuted task),
	// POST /api/conversations and POST /api/master/sessions auto-create it cleanly.
	if err := os.RemoveAll(taskDir); err != nil {
		t.Fatal(err)
	}

	convRec := httptest.NewRecorder()
	s.pgCreateConversation(convRec, httptest.NewRequest(http.MethodPost, "/api/conversations",
		strings.NewReader(`{"agent_key":"auto","title":"Task WS Chat","context_task_id":`+task.ID+`,"workspace_path":"tasks/`+task.ID+`"}`)))
	if convRec.Code != http.StatusOK {
		t.Fatalf("pgCreateConversation with tasks/%s status=%d body=%s", task.ID, convRec.Code, convRec.Body.String())
	}

	if err := os.RemoveAll(taskDir); err != nil {
		t.Fatal(err)
	}
	masterRec := httptest.NewRecorder()
	s.masterCreateSession(masterRec, httptest.NewRequest(http.MethodPost, "/api/master/sessions",
		strings.NewReader(`{"title":"Task WS Master","context_task_id":`+task.ID+`,"workspace_path":"tasks/`+task.ID+`"}`)))
	if masterRec.Code != http.StatusCreated {
		t.Fatalf("masterCreateSession with tasks/%s status=%d body=%s", task.ID, masterRec.Code, masterRec.Body.String())
	}
	if fi, err := os.Stat(taskDir); err != nil || !fi.IsDir() {
		t.Fatalf("expected tasks/%s dir to be recreated on workspace_path bind, err=%v", task.ID, err)
	}

	// 3. Nonexistent task ID must still return 400.
	badRec := httptest.NewRecorder()
	s.pgCreateConversation(badRec, httptest.NewRequest(http.MethodPost, "/api/conversations",
		strings.NewReader(`{"agent_key":"auto","workspace_path":"tasks/999999999"}`)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for nonexistent task workspace_path, got %d (%s)", badRec.Code, badRec.Body.String())
	}
}

func TestResolveTaskSourceDirAndMasterStaging(t *testing.T) {
	dir := t.TempDir()
	s := &Server{m: &Manager{dir: dir}}

	// 1. Absolute path inside workspace root is safely normalized to workspace-relative.
	insideAbs := filepath.Join(dir, "master", "43", "doomv4_leviathan")
	if err := os.MkdirAll(insideAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	crackme := filepath.Join(insideAbs, "DoomV4.exe")
	if err := os.WriteFile(crackme, []byte("MZ\x90\x00test-pe"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := s.resolveTaskSourceDir(insideAbs)
	if err != nil {
		t.Fatalf("resolveTaskSourceDir(insideAbs) unexpected err: %v", err)
	}
	if got != "master/43/doomv4_leviathan" {
		t.Fatalf("resolveTaskSourceDir(insideAbs)=%q, want master/43/doomv4_leviathan", got)
	}

	// 2. Absolute path outside workspace root must still be rejected.
	outsideAbs := filepath.Join(t.TempDir(), "outside")
	if _, err := s.resolveTaskSourceDir(outsideAbs); !errors.Is(err, db.ErrSourceDirInvalid) {
		t.Fatalf("resolveTaskSourceDir(outsideAbs) err=%v, want ErrSourceDirInvalid", err)
	}

	// 3. Master Agent staging: when Master unpacked into master/43/doomv4_leviathan
	// and passed relative source_dir="doomv4_leviathan", stageMasterTaskSourceDir copies
	// the files into <dataDir>/doomv4_leviathan so workers & Workspace UI see them immediately.
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{SessionID: "master-43"})
	staged := s.stageMasterTaskSourceDir(ctx, "doomv4_leviathan")
	if staged != "doomv4_leviathan" {
		t.Fatalf("stageMasterTaskSourceDir=%q, want doomv4_leviathan", staged)
	}
	stagedFile := filepath.Join(dir, "doomv4_leviathan", "DoomV4.exe")
	raw, err := os.ReadFile(stagedFile)
	if err != nil || string(raw) != "MZ\x90\x00test-pe" {
		t.Fatalf("expected crackme staged to %s, got data=%q err=%v", stagedFile, string(raw), err)
	}
}

func TestTaskWorkspaceExposesBothSourceDirAndRunArtifacts(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	srcRel := "workspaces/crackme-re"
	srcAbs := filepath.Join(m.dir, filepath.FromSlash(srcRel))
	if err := os.MkdirAll(srcAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcAbs, "crackme.bin"), makeFakeELF64Header(4096, 0x401000), 0o644); err != nil {
		t.Fatal(err)
	}

	task, err := m.CreateTaskWithOptions("Crackme RE", "Keygen crackme.bin", db.TaskCreateOptions{
		TaskKind:  db.TaskKindReverseEngineering,
		SourceDir: srcRel,
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{DeleteFiles: true}) })

	// Worker writes analysis files into tasks/<id>/i99/analysis.txt.
	workerDir := filepath.Join(m.dir, "tasks", task.ID, "i99")
	if err := os.MkdirAll(workerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workerDir, "strings.txt"), []byte("DOOM4{test}"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/workspace", nil)
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	s.taskWorkspace(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("taskWorkspace status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		TaskID           string    `json:"task_id"`
		WorkspaceRoot    string    `json:"workspace_root"`
		SourceDir        string    `json:"source_dir"`
		ArtifactsDir     string    `json:"artifacts_dir"`
		Entries          []wsEntry `json:"entries"`
		ArtifactsEntries []wsEntry `json:"artifacts_entries"`
		Stats            wsStats   `json:"stats"`
		ArtifactsStats   wsStats   `json:"artifacts_stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode taskWorkspace: %v", err)
	}
	if resp.WorkspaceRoot != srcRel || resp.SourceDir != srcRel {
		t.Fatalf("unexpected source root: %+v", resp)
	}
	if resp.ArtifactsDir != "tasks/"+task.ID {
		t.Fatalf("ArtifactsDir=%q, want tasks/%s", resp.ArtifactsDir, task.ID)
	}
	if resp.Stats.FileCount != 1 || len(resp.Entries) != 1 || resp.Entries[0].Name != "crackme.bin" {
		t.Fatalf("expected crackme.bin in source entries, got entries=%+v stats=%+v", resp.Entries, resp.Stats)
	}
	if resp.ArtifactsStats.FileCount != 1 || len(resp.ArtifactsEntries) != 1 || resp.ArtifactsEntries[0].Name != "i99" {
		t.Fatalf("expected i99 in artifacts entries, got entries=%+v stats=%+v", resp.ArtifactsEntries, resp.ArtifactsStats)
	}
}

func TestWorkspaceEndpointsAvoidBulkFileReadsAndStayFast(t *testing.T) {
	s, m := newWorkspaceTestServer(t)

	srcRel := "workspaces/huge-tree"
	srcAbs := filepath.Join(m.dir, filepath.FromSlash(srcRel))
	const dirCount = 85
	const filesPerDir = 100 // 8,500 files total, exceeding workspaceStatsEntryCap (5,000)
	nulPayload := []byte{0x00, 0x01, 0x02, 'b', 'i', 'n'}
	for d := 0; d < dirCount; d++ {
		sub := filepath.Join(srcAbs, "dir_"+strconv.Itoa(d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < filesPerDir; f++ {
			name := filepath.Join(sub, "item_"+strconv.Itoa(f)+".txt")
			if err := os.WriteFile(name, nulPayload, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	task, err := m.CreateTaskWithOptions("Large workspace", "Verify fast stats without bulk file opens", db.TaskCreateOptions{
		SourceDir: srcRel,
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{DeleteFiles: true}) })

	start := time.Now()
	twReq := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/workspace", nil)
	twReq.SetPathValue("id", task.ID)
	twRec := httptest.NewRecorder()
	s.taskWorkspace(twRec, twReq)
	twElapsed := time.Since(start)
	if twRec.Code != http.StatusOK {
		t.Fatalf("taskWorkspace status=%d body=%s", twRec.Code, twRec.Body.String())
	}
	var twResp struct {
		Entries []wsEntry `json:"entries"`
		Stats   wsStats   `json:"stats"`
	}
	if err := json.Unmarshal(twRec.Body.Bytes(), &twResp); err != nil {
		t.Fatalf("decode taskWorkspace: %v", err)
	}
	if twResp.Stats.FileCount != workspaceStatsEntryCap {
		t.Fatalf("expected capped FileCount=%d, got %d", workspaceStatsEntryCap, twResp.Stats.FileCount)
	}
	if twResp.Stats.BinaryCount != 0 {
		t.Fatalf("workspacePathStats must not open/read .txt file contents for binary probing, got BinaryCount=%d", twResp.Stats.BinaryCount)
	}
	if twElapsed > 2*time.Second {
		t.Fatalf("taskWorkspace took %v on 8,500 files; expected fast metadata", twElapsed)
	}

	startCtx := time.Now()
	ctxRec := httptest.NewRecorder()
	s.wsContext(ctxRec, httptest.NewRequest(http.MethodGet, "/api/workspace/context?path="+srcRel, nil))
	ctxElapsed := time.Since(startCtx)
	if ctxRec.Code != http.StatusOK {
		t.Fatalf("wsContext status=%d body=%s", ctxRec.Code, ctxRec.Body.String())
	}
	var ctxResp struct {
		Stats wsStats `json:"stats"`
	}
	if err := json.Unmarshal(ctxRec.Body.Bytes(), &ctxResp); err != nil {
		t.Fatalf("decode wsContext: %v", err)
	}
	if ctxResp.Stats.FileCount != workspaceStatsEntryCap || ctxResp.Stats.BinaryCount != 0 {
		t.Fatalf("unexpected wsContext stats on 8,500 .txt files: %+v", ctxResp.Stats)
	}
	if ctxElapsed > 2*time.Second {
		t.Fatalf("wsContext took %v on 8,500 files; expected fast metadata", ctxElapsed)
	}

	// Single-file wsRead still inspects content/4KiB header and detects the NUL-byte .txt file as binary.
	readRec := httptest.NewRecorder()
	s.wsRead(readRec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+srcRel+"/dir_0/item_0.txt", nil))
	if readRec.Code != http.StatusOK {
		t.Fatalf("wsRead status=%d body=%s", readRec.Code, readRec.Body.String())
	}
	var readResp map[string]any
	if err := json.Unmarshal(readRec.Body.Bytes(), &readResp); err != nil {
		t.Fatal(err)
	}
	if readResp["binary"] != true {
		t.Fatalf("wsRead must still detect NUL-byte file as binary: %#v", readResp)
	}
}

func TestWorkspacePathStatsAvoidsFileReadsAndStaysFast(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	s := &Server{m: &Manager{dir: workDir}}

	srcRel := "workspaces/huge-tree-nodb"
	srcAbs := filepath.Join(workDir, filepath.FromSlash(srcRel))
	const dirCount = 85
	const filesPerDir = 100 // 8,500 files total
	nulPayload := []byte{0x00, 0x01, 0x02, 'b', 'i', 'n'}
	for d := 0; d < dirCount; d++ {
		sub := filepath.Join(srcAbs, "dir_"+strconv.Itoa(d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < filesPerDir; f++ {
			name := filepath.Join(sub, "item_"+strconv.Itoa(f)+".txt")
			if err := os.WriteFile(name, nulPayload, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	start := time.Now()
	stats := workspacePathStats(srcAbs)
	elapsed := time.Since(start)
	if stats.FileCount != workspaceStatsEntryCap {
		t.Fatalf("expected capped FileCount=%d, got %d", workspaceStatsEntryCap, stats.FileCount)
	}
	if stats.BinaryCount != 0 {
		t.Fatalf("workspacePathStats must not read .txt file contents, got BinaryCount=%d", stats.BinaryCount)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("workspacePathStats took %v on 8,500 files", elapsed)
	}

	// Verify wsContext and taskWorkspace (with no PG manager) also stay fast and avoid reading files.
	task := &Task{ID: "42", SourceDir: srcRel}
	s.m.tasks = map[string]*Task{"42": task}

	twReq := httptest.NewRequest(http.MethodGet, "/api/tasks/42/workspace", nil)
	twReq.SetPathValue("id", "42")
	twRec := httptest.NewRecorder()
	s.taskWorkspace(twRec, twReq)
	if twRec.Code != http.StatusOK {
		t.Fatalf("taskWorkspace status=%d body=%s", twRec.Code, twRec.Body.String())
	}
	var twResp struct {
		Stats wsStats `json:"stats"`
	}
	if err := json.Unmarshal(twRec.Body.Bytes(), &twResp); err != nil {
		t.Fatal(err)
	}
	if twResp.Stats.FileCount != workspaceStatsEntryCap || twResp.Stats.BinaryCount != 0 {
		t.Fatalf("unexpected taskWorkspace stats: %+v", twResp.Stats)
	}

	ctxRec := httptest.NewRecorder()
	s.wsContext(ctxRec, httptest.NewRequest(http.MethodGet, "/api/workspace/context?path="+srcRel, nil))
	if ctxRec.Code != http.StatusOK {
		t.Fatalf("wsContext status=%d body=%s", ctxRec.Code, ctxRec.Body.String())
	}
	var ctxResp struct {
		Stats wsStats `json:"stats"`
	}
	if err := json.Unmarshal(ctxRec.Body.Bytes(), &ctxResp); err != nil {
		t.Fatal(err)
	}
	if ctxResp.Stats.FileCount != workspaceStatsEntryCap || ctxResp.Stats.BinaryCount != 0 {
		t.Fatalf("unexpected wsContext stats: %+v", ctxResp.Stats)
	}

	// Single-file wsRead still reads the 4 KiB header and flags the NUL-byte .txt file as binary.
	readRec := httptest.NewRecorder()
	s.wsRead(readRec, httptest.NewRequest(http.MethodGet, "/api/workspace/read?path="+srcRel+"/dir_0/item_0.txt", nil))
	if readRec.Code != http.StatusOK {
		t.Fatalf("wsRead status=%d body=%s", readRec.Code, readRec.Body.String())
	}
	var readResp map[string]any
	if err := json.Unmarshal(readRec.Body.Bytes(), &readResp); err != nil {
		t.Fatal(err)
	}
	if readResp["binary"] != true {
		t.Fatalf("wsRead must still detect NUL-byte file as binary: %#v", readResp)
	}
}
