package web

// Handler-level regressions for the fixes that followed the 2026-11-28 code
// review.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gtsteffaniak/filebrowser/backend/internal/database/users"
	"github.com/gtsteffaniak/filebrowser/backend/internal/relay"
	"github.com/gtsteffaniak/filebrowser/backend/internal/state"
	"github.com/gtsteffaniak/filebrowser/backend/internal/utils"
	"github.com/gtsteffaniak/filebrowser/backend/pkg/indexing"
	"github.com/gtsteffaniak/filebrowser/backend/pkg/settings"
)

// newRelayHTTPUser creates a login user with the given scope and permissions
// on the test source (the same shape as setupRelayHTTPTest's users).
func newRelayHTTPUser(t *testing.T, name, scope, sourcePath string, perms users.SourceFilePermissions) *users.User {
	t.Helper()
	u := &users.User{
		FrontendUser:             users.FrontendUser{Username: name},
		BackendScopes:            []users.BackendScope{{Path: sourcePath, Scope: scope}},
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

// An omitted reserveMB means the D-03 default, not 0 (todo.md 18.4).
func TestRelayStartOmittedReserveUsesDefault(t *testing.T) {
	admin, _, source, _ := setupRelayHTTPTest(t)
	up := rangeUpstream(t, make([]byte, 8<<20))
	body := fmt.Sprintf(`{"url":%q,"source":%q,"dir":"/relay","chunkSizeMB":4}`, up.URL+"/model.bin", source)
	if status, resp := callRelayAs(t, relayStartHandler, admin, http.MethodPost, "/api/relay/start", body); status != http.StatusOK {
		t.Fatalf("start: %d %s", status, resp)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(settings.Config.Server.DatabaseV2.Path), relay.StateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ReserveBytes int64 `json:"reserveBytes"`
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatal(err)
	}
	if task.ReserveBytes != relay.DefaultReserveBytes {
		t.Fatalf("an omitted reserveMB must mean %d bytes, got %d", relay.DefaultReserveBytes, task.ReserveBytes)
	}
}

// Cancel keeps working when the source became read-only or vanished: the task
// slot must not stay occupied forever.
func TestRelayCancelWhenSourceIsUnusable(t *testing.T) {
	admin, _, source, _ := setupRelayHTTPTest(t)
	up := rangeUpstream(t, make([]byte, 8<<20))
	body := fmt.Sprintf(`{"url":%q,"source":%q,"dir":"/relay","chunkSizeMB":4,"reserveMB":0}`, up.URL+"/model.bin", source)
	if status, resp := callRelayAs(t, relayStartHandler, admin, http.MethodPost, "/api/relay/start", body); status != http.StatusOK {
		t.Fatalf("start: %d %s", status, resp)
	}
	indexing.GetIndex(source).Config.ReadOnly = true
	if status, resp := callRelayAs(t, relayNextHandler, admin, http.MethodPost, "/api/relay/next", ""); status != http.StatusForbidden {
		t.Fatalf("next on a read-only source must still be 403, got %d %s", status, resp)
	}
	if status, resp := callRelayAs(t, relayCancelHandler, admin, http.MethodPost, "/api/relay/cancel", ""); status != http.StatusOK {
		t.Fatalf("cancel on a read-only source: %d %s", status, resp)
	}
	if st := relay.Default().Status(); st.State != relay.StateNone {
		t.Fatalf("the task must be gone, got %s", st.State)
	}
}

// DENY rules apply to the symlink-resolved directory, like ResourcePostHandler;
// an ordinary directory keeps working.
func TestRelayMergeDeniesSymlinkIntoDeniedDir(t *testing.T) {
	_, _, source, sourcePath := setupRelayHTTPTest(t)
	bob := newRelayHTTPUser(t, "relaybob", "/", sourcePath,
		users.SourceFilePermissions{View: true, Download: true, Modify: true, Create: true, Delete: true})
	if err := state.DenyUser(sourcePath, utils.IndexPathFromNormalized("/secret", true), "relaybob"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"secret", "public"} {
		if err := os.MkdirAll(filepath.Join(sourcePath, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourcePath, "secret", "x.part0001"), []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcePath, "public", "y.part0001"), []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "secret"), filepath.Join(sourcePath, "public", "link")); err != nil {
		t.Fatal(err)
	}
	merge := func(dir, part string) int {
		body := fmt.Sprintf(`{"source":%q,"dir":%q,"parts":[%q],"outputName":"out.bin","skipManifestCheck":true}`, source, dir, part)
		status, resp := callRelayAs(t, relayMergeHandler, bob, http.MethodPost, "/api/relay/merge", body)
		if status != http.StatusOK && status != http.StatusForbidden {
			t.Fatalf("merge in %s: unexpected %d %s", dir, status, resp)
		}
		return status
	}
	if status := merge("/public/link", "x.part0001"); status != http.StatusForbidden {
		t.Fatalf("a merge through a symlink into a denied directory must be 403, got %d", status)
	}
	if status := merge("/secret", "x.part0001"); status != http.StatusForbidden {
		t.Fatalf("a merge in the denied directory itself must be 403, got %d", status)
	}
	if _, err := os.Stat(filepath.Join(sourcePath, "secret", "out.bin")); err == nil {
		t.Fatal("no output may be written into the denied directory")
	}
	if status := merge("/public", "y.part0001"); status != http.StatusOK {
		t.Fatalf("a merge in an ordinary directory must still work, got %d", status)
	}
}
