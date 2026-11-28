package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gtsteffaniak/filebrowser/backend/internal/app"
	dbsql "github.com/gtsteffaniak/filebrowser/backend/internal/database/sql"
	"github.com/gtsteffaniak/filebrowser/backend/internal/database/users"
	"github.com/gtsteffaniak/filebrowser/backend/internal/relay"
	"github.com/gtsteffaniak/filebrowser/backend/internal/state"
	"github.com/gtsteffaniak/filebrowser/backend/pkg/indexing"
	"github.com/gtsteffaniak/filebrowser/backend/pkg/settings"
)

// setupRelayHTTPTest wires a real state store, two users and a real index for
// one source, then installs a relay manager whose client can reach loopback.
// It returns the admin user, a restricted user, and the source name/path.
func setupRelayHTTPTest(t *testing.T) (admin, limited *users.User, sourceName, sourcePath string) {
	t.Helper()
	lockWebGlobals(t)
	sourcePath = filepath.Join(t.TempDir(), "srv")
	if err := os.MkdirAll(sourcePath, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "relay-http-test.sqlite")
	settings.Config.Server.DatabaseV2.Path = dbPath
	if _, err := state.Initialize(dbPath); err != nil {
		t.Fatal(err)
	}
	app.MustWireServices(state.Default())
	stopTranscodeManagerOnCleanup(t)
	t.Cleanup(func() { state.Close() })

	sourceName = "RelaySrc"
	settings.Config.Server.SourceMap = map[string]*settings.Source{
		sourcePath: {Path: sourcePath, Name: sourceName},
	}
	settings.Config.Server.NameToSource = map[string]*settings.Source{
		sourceName: settings.Config.Server.SourceMap[sourcePath],
	}
	settings.InitializeUserResolvers()

	allPerms := users.SourceFilePermissions{View: true, Download: true, Modify: true, Create: true, Delete: true}
	newUser := func(name string, scope string, perms users.SourceFilePermissions) *users.User {
		u := &users.User{
			FrontendUser: users.FrontendUser{Username: name},
			BackendScopes: []users.BackendScope{
				{Path: sourcePath, Scope: scope},
			},
			BackendSourcePermissions: map[string]users.SourceFilePermissions{sourcePath: perms},
			Version:                  users.SourcePermissionsMigrationVersion,
		}
		if err := state.CreateUser(u, ""); err != nil {
			t.Fatal(err)
		}
		u.BackendScopes = []users.BackendScope{{Path: sourcePath, Scope: scope}}
		u.BackendSourcePermissions = map[string]users.SourceFilePermissions{sourcePath: perms}
		if err := state.UpdateUser(u, "", "backendScopes"); err != nil {
			t.Fatal(err)
		}
		if err := state.UpdateUser(u, "", "backendSourcePermissions"); err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin = newUser("relayadmin", "/", allPerms)
	admin.Permissions = users.Permissions{Admin: true}
	if err := state.UpdateUser(admin, "", "permissions"); err != nil {
		t.Fatal(err)
	}
	limited = newUser("relaylimited", "/sub", users.SourceFilePermissions{View: true, Download: true})

	// A real index backed by a real SQLite index DB, so RefreshDirectory can run.
	settings.Config.Server.CacheDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(settings.Config.Server.CacheDir, "sql"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, _, err := dbsql.NewIndexDB("relay_http", "OFF", 1000, 32, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	origDB := indexing.GetIndexDB()
	t.Cleanup(func() { indexing.SetIndexDBForTesting(origDB) })
	indexing.SetIndexDBForTesting(db)
	// IndexingDisabled keeps Initialize from starting the scanner goroutine:
	// upstream's setupMultiScanner writes idx.schedulerStop while that goroutine
	// already reads it, a race that only shows when Initialize is called
	// synchronously (production uses `go Initialize`). The trade-off is that
	// RefreshDirectory becomes a no-op here; it is still exercised for "called
	// without crashing", and FR-33 is verified on a real deployment (T16).
	src := &settings.Source{Name: sourceName, Path: sourcePath}
	src.Config.ResolvedRules.IndexingDisabled = true
	indexing.Initialize(src, true, false)
	t.Cleanup(func() {
		indexing.StopAllScanners()
		indexing.ClearTestIndices()
	})

	m, err := relay.NewManager(context.Background(), &http.Client{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	relay.SetDefault(m)
	return admin, limited, sourceName, sourcePath
}

// rangeUpstream serves data with Range support for the integration test.
func rangeUpstream(t *testing.T, data []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		var a, b int64
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &a, &b); err != nil || a < 0 || b >= int64(len(data)) || a > b {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("ETag", `"int-etag"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[a : b+1])
	}))
	t.Cleanup(srv.Close)
	return srv
}

func callRelay(t *testing.T, h HandleFunc, u *users.User, method string, body string) (int, string) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/api/relay/x", nil)
	} else {
		req = httptest.NewRequest(method, "/api/relay/x", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	status, err := h(rec, req, &Context{User: u})
	if err != nil {
		return status, fmt.Sprintf(`{"status":%d,"message":%q}`, status, err.Error())
	}
	return status, rec.Body.String()
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestRelayHTTPFlow drives the whole download side through the HTTP handlers
// against a real index: preview, start, next, status, confirm with auto-next,
// until finished. Part files must appear in the source directory, carry the
// right hashes, and be removed on confirm.
func TestRelayHTTPFlow(t *testing.T) {
	admin, _, sourceName, sourcePath := setupRelayHTTPTest(t)
	data := make([]byte, 5<<20)
	for i := range data {
		data[i] = byte(i*13 + 1)
	}
	up := rangeUpstream(t, data)

	startBody := func(extra string) string {
		return fmt.Sprintf(`{"url":%q,"source":%q,"dir":"/relay"%s}`, up.URL+"/model.bin", sourceName, extra)
	}

	// FR-04 preview: reports the plan, creates nothing.
	status, body := callRelay(t, relayStartHandler, admin, http.MethodPost, startBody(`,"chunkSizeMB":2,"dryRun":true`))
	if status != http.StatusOK || !strings.Contains(body, `"state":"preview"`) || !strings.Contains(body, `"total":3`) {
		t.Fatalf("preview: status=%d body=%s", status, body)
	}
	if _, err := os.Stat(filepath.Join(sourcePath, "relay")); !os.IsNotExist(err) {
		t.Fatalf("preview must not create the directory: %v", err)
	}

	// FR-02 / FR-05 start.
	status, body = callRelay(t, relayStartHandler, admin, http.MethodPost, startBody(`,"chunkSizeMB":2`))
	if status != http.StatusOK || !strings.Contains(body, `"state":"idle"`) {
		t.Fatalf("start: status=%d body=%s", status, body)
	}
	if _, err := os.Stat(filepath.Join(sourcePath, "relay", "model.bin.manifest.json")); err != nil {
		t.Fatalf("manifest missing after start: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(settings.Config.Server.DatabaseV2.Path) + "/relay-task.json"); err != nil {
		t.Fatalf("state file must live next to the database: %v", err)
	}

	waitReady := func(part int) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			_, statusBody := callRelay(t, relayStatusHandler, admin, http.MethodGet, "")
			var st relay.Status
			if err := json.Unmarshal([]byte(statusBody), &st); err != nil {
				t.Fatalf("status json: %v (%s)", err, statusBody)
			}
			if st.State == relay.StateReady && st.Current == part {
				s, e := int64(part-1)*2<<20, int64(part)*2<<20-1
				if e >= int64(len(data)) {
					e = int64(len(data)) - 1
				}
				if st.CurrentPart == nil || st.CurrentPart.SHA256 == nil || *st.CurrentPart.SHA256 != shaHex(data[s:e+1]) {
					t.Fatalf("part %d hash mismatch via status", part)
				}
				return
			}
			if st.State == relay.StateError {
				t.Fatalf("unexpected error: %v", *st.Error)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for part %d", part)
	}

	// FR-06 next, then FR-11 confirm with auto-next for the remaining parts.
	status, body = callRelay(t, relayNextHandler, admin, http.MethodPost, "")
	if status != http.StatusOK || !strings.Contains(body, `"current":1`) {
		t.Fatalf("next: status=%d body=%s", status, body)
	}
	for part := 1; part <= 3; part++ {
		waitReady(part)
		partPath := filepath.Join(sourcePath, "relay", fmt.Sprintf("model.bin.part%04d", part))
		onDisk, err := os.ReadFile(partPath)
		if err != nil {
			t.Fatalf("part %d not visible in the source dir: %v", part, err)
		}
		s, e := int64(part-1)*2<<20, int64(part)*2<<20-1
		if e >= int64(len(data)) {
			e = int64(len(data)) - 1
		}
		if shaHex(onDisk) != shaHex(data[s:e+1]) {
			t.Fatalf("part %d on disk differs", part)
		}
		want := relay.StateDownloading
		if part == 3 {
			want = relay.StateFinished
		}
		status, body = callRelay(t, relayConfirmHandler, admin, http.MethodPost, `{"startNext":true}`)
		if status != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"state":%q`, want)) {
			t.Fatalf("confirm %d: status=%d body=%s", part, status, body)
		}
		if _, err := os.Stat(partPath); !os.IsNotExist(err) {
			t.Fatalf("confirmed part %d must be deleted: %v", part, err)
		}
	}
	_, body = callRelay(t, relayStatusHandler, admin, http.MethodGet, "")
	if !strings.Contains(body, `"state":"finished"`) || !strings.Contains(body, strconv.Itoa(len(data))) {
		t.Fatalf("final status: %s", body)
	}
}

// TestRelayHTTPPermissions covers FR-29-style checks on the download side:
// no create permission, a directory outside the user's scope, an unknown
// source, and the SSRF rejection all surface as the right status codes.
func TestRelayHTTPPermissions(t *testing.T) {
	admin, limited, sourceName, sourcePath := setupRelayHTTPTest(t)
	up := rangeUpstream(t, make([]byte, 1<<20))
	body := func(dir string) string {
		return fmt.Sprintf(`{"url":%q,"source":%q,"dir":%q}`, up.URL+"/x.bin", sourceName, dir)
	}

	cases := []struct {
		name string
		user *users.User
		body string
		want int
	}{
		{"no create permission", limited, body("/sub/relay"), http.StatusForbidden},
		{"dir outside scope", limited, body("/other"), http.StatusForbidden},
		{"unknown source", admin, fmt.Sprintf(`{"url":%q,"source":"nope","dir":"/relay"}`, up.URL), http.StatusNotFound},
		{"file scheme", admin, fmt.Sprintf(`{"url":"file:///etc/passwd","source":%q,"dir":"/relay"}`, sourceName), http.StatusBadRequest},
		// Loopback rejection is covered by relay.TestClientDialBlocksPrivate and
		// the curl smoke test: this suite deliberately uses a client that can
		// reach the loopback upstream.
	}
	for _, c := range cases {
		status, _ := callRelay(t, relayStartHandler, c.user, http.MethodPost, c.body)
		if status != c.want {
			t.Errorf("%s: status=%d want %d", c.name, status, c.want)
		}
	}

	// A traversal-looking dir is normalized inside the source, never outside it.
	status, resp := callRelay(t, relayStartHandler, admin, http.MethodPost, body("/sub/../../relay"))
	if status != http.StatusOK {
		t.Fatalf("normalized dir should be accepted, got %d: %s", status, resp)
	}
	if !strings.Contains(resp, `"dir":"/relay"`) {
		t.Fatalf("dir must be normalized to /relay, got %s", resp)
	}
	if _, err := os.Stat(filepath.Join(sourcePath, "relay", "x.bin.manifest.json")); err != nil {
		t.Fatalf("manifest must land inside the source: %v", err)
	}
	// Nothing was written outside the source root.
	if _, err := os.Stat("/relay"); !os.IsNotExist(err) {
		t.Fatalf("nothing may be created at the filesystem root: %v", err)
	}
}

// writeRelayParts writes data as base.partNNNN plus its manifest into dir.
func writeRelayParts(t *testing.T, dir, base string, data []byte, chunk int) []string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	var hashes []*string
	for i, start := 0, 0; start < len(data); i, start = i+1, start+chunk {
		end := min(start+chunk, len(data))
		name := fmt.Sprintf("%s.part%04d", base, i+1)
		if err := os.WriteFile(filepath.Join(dir, name), data[start:end], 0o644); err != nil {
			t.Fatal(err)
		}
		h := shaHex(data[start:end])
		names = append(names, name)
		hashes = append(hashes, &h)
	}
	mf := map[string]any{"version": 1, "name": base, "originalName": base, "size": len(data), "chunk": chunk, "total": len(names), "hashes": hashes, "createdAt": "2026-11-27T00:00:00Z"}
	b, _ := json.Marshal(mf)
	if err := os.WriteFile(filepath.Join(dir, base+".manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return names
}

func callRelayAs(t *testing.T, h HandleFunc, u *users.User, method, target, body string) (int, string) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	status, err := h(rec, req, &Context{User: u})
	if err != nil {
		return status, fmt.Sprintf(`{"status":%d,"message":%q}`, status, err.Error())
	}
	return status, rec.Body.String()
}

// TestRelayMergeHTTP covers FR-29 permissions and the handler round trip for
// merging: a non-admin with download+create may merge; without create, or
// without delete when deleting, the request is refused.
func TestRelayMergeHTTP(t *testing.T) {
	admin, limited, sourceName, sourcePath := setupRelayHTTPTest(t)

	// A login-only user that may download and create but not delete.
	noDelete := &users.User{
		FrontendUser:             users.FrontendUser{Username: "relaynodelete"},
		BackendScopes:            []users.BackendScope{{Path: sourcePath, Scope: "/"}},
		BackendSourcePermissions: map[string]users.SourceFilePermissions{sourcePath: {View: true, Download: true, Create: true}},
		Version:                  users.SourcePermissionsMigrationVersion,
	}
	if err := state.CreateUser(noDelete, ""); err != nil {
		t.Fatal(err)
	}

	data := make([]byte, 3<<20)
	for i := range data {
		data[i] = byte(i*5 + 9)
	}
	dir := filepath.Join(sourcePath, "parts")
	parts := writeRelayParts(t, dir, "model.bin", data, 1<<20)
	body := func(extra string) string {
		p, _ := json.Marshal(parts)
		return fmt.Sprintf(`{"source":%q,"dir":"/parts","parts":%s%s}`, sourceName, p, extra)
	}

	// No create permission: 403 before anything is touched.
	if status, resp := callRelayAs(t, relayMergeHandler, limited, http.MethodPost, "/api/relay/merge", body("")); status != http.StatusForbidden {
		t.Fatalf("limited user without create: status=%d body=%s", status, resp)
	}
	// create but not delete, asking to delete parts: 403.
	if status, resp := callRelayAs(t, relayMergeHandler, noDelete, http.MethodPost, "/api/relay/merge", body(`,"deleteParts":true`)); status != http.StatusForbidden {
		t.Fatalf("no-delete user asking deleteParts: status=%d body=%s", status, resp)
	}
	// Conflicting options are a 400 from the handler.
	if status, resp := callRelayAs(t, relayMergeHandler, admin, http.MethodPost, "/api/relay/merge", body(`,"deleteParts":true,"deleteWhileMerging":true`)); status != http.StatusBadRequest {
		t.Fatalf("conflicting delete options: status=%d body=%s", status, resp)
	}

	// The login-only user with download+create may merge without deleting.
	status, resp := callRelayAs(t, relayMergeHandler, noDelete, http.MethodPost, "/api/relay/merge", body(""))
	if status != http.StatusOK || !strings.Contains(resp, `"state":"running"`) {
		t.Fatalf("merge start: status=%d body=%s", status, resp)
	}
	var started relay.MergeStatus
	if err := json.Unmarshal([]byte(resp), &started); err != nil {
		t.Fatal(err)
	}
	var st relay.MergeStatus
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, s := callRelayAs(t, relayMergeStatusHandler, noDelete, http.MethodGet, "/api/relay/merge/status?id="+started.ID, "")
		if json.Unmarshal([]byte(s), &st) == nil && st.State != relay.MergeRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.State != relay.MergeDone || st.VerifiedParts != 3 {
		t.Fatalf("merge result: %+v", st)
	}
	out, err := os.ReadFile(filepath.Join(dir, "model.bin"))
	if err != nil || shaHex(out) != shaHex(data) {
		t.Fatalf("merged output wrong: %v", err)
	}
	for _, p := range parts {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("parts must remain when not asked to delete: %v", err)
		}
	}
	// Unknown job id is 404; a different user may not read someone else's job.
	if status, _ := callRelayAs(t, relayMergeStatusHandler, noDelete, http.MethodGet, "/api/relay/merge/status?id=bogus", ""); status != http.StatusNotFound {
		t.Fatalf("unknown merge id: %d", status)
	}
	// The job above belongs to noDelete, so even an admin may not read it.
	if status, _ := callRelayAs(t, relayMergeStatusHandler, admin, http.MethodGet, "/api/relay/merge/status?id="+started.ID, ""); status != http.StatusForbidden {
		t.Fatalf("another user reading a merge status: %d", status)
	}
	// Without a manifest and without the explicit skip the merge is refused (428).
	if err := os.Remove(filepath.Join(dir, "model.bin.manifest.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "model.bin")); err != nil {
		t.Fatal(err)
	}
	if status, _ := callRelayAs(t, relayMergeHandler, admin, http.MethodPost, "/api/relay/merge", body("")); status != 428 {
		t.Fatalf("missing manifest without skip: %d", status)
	}
	if status, _ := callRelayAs(t, relayMergeHandler, admin, http.MethodPost, "/api/relay/merge", body(`,"skipManifestCheck":true`)); status != http.StatusOK {
		t.Fatalf("missing manifest with skip: %d", status)
	}
}

// TestRelayMergeHTTPWindowsStyleDir feeds the "Windows" role's path shape
// through the real handler on this OS: backslashes, a drive-like prefix,
// Chinese characters and spaces. It covers the path normalisation and file
// operations; the Windows-specific separators at runtime still need a real
// Windows run (T10).
func TestRelayMergeHTTPWindowsStyleDir(t *testing.T) {
	admin, _, sourceName, sourcePath := setupRelayHTTPTest(t)
	// What utils.SanitizePath makes of `D:\模型 文件\分片`: backslashes become
	// slashes and the result is anchored inside the source.
	dir := filepath.Join(sourcePath, "D:", "模型 文件", "分片")
	data := make([]byte, 2<<20)
	for i := range data {
		data[i] = byte(i * 17)
	}
	parts := writeRelayParts(t, dir, "模型 v1.bin", data, 1<<20)
	p, _ := json.Marshal(parts)
	body := fmt.Sprintf(`{"source":%q,"dir":"D:\\模型 文件\\分片","parts":%s}`, sourceName, p)
	status, resp := callRelayAs(t, relayMergeHandler, admin, http.MethodPost, "/api/relay/merge", body)
	if status != http.StatusOK || !strings.Contains(resp, `"state":"running"`) {
		t.Fatalf("merge with a Windows-style dir: status=%d body=%s", status, resp)
	}
	var started relay.MergeStatus
	if err := json.Unmarshal([]byte(resp), &started); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, s := callRelayAs(t, relayMergeStatusHandler, admin, http.MethodGet, "/api/relay/merge/status?id="+started.ID, "")
		st := relay.MergeStatus{}
		if json.Unmarshal([]byte(s), &st) == nil && st.State != relay.MergeRunning {
			if st.State != relay.MergeDone {
				t.Fatalf("merge ended in %s: %v", st.State, st.Error)
			}
			out, err := os.ReadFile(filepath.Join(dir, "模型 v1.bin"))
			if err != nil || shaHex(out) != shaHex(data) {
				t.Fatalf("output wrong: %v", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("merge did not finish")
}
