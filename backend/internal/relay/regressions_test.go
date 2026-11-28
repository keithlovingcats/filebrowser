package relay

// Regression tests for the fixes that followed the 2026-11-28 code review.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gtsteffaniak/filebrowser/backend/pkg/settings"
)

// A broken relay-task.json must not keep the whole server from starting.
func TestBrokenStateFileIsParkedAside(t *testing.T) {
	dir := t.TempDir()
	settings.Config.Server.DatabaseV2.Path = filepath.Join(dir, "filebrowser.sqlite")
	if err := os.WriteFile(statePath(), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := newManager(context.Background(), &http.Client{})
	if err != nil {
		t.Fatalf("a broken state file must not fail startup: %v", err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	if st := m.Status(); st.State != StateNone {
		t.Fatalf("expected no task, got %s", st.State)
	}
	if _, err := os.Stat(statePath() + ".bad"); err != nil {
		t.Fatalf("the broken file must be parked next to itself: %v", err)
	}
}

// A failed state write in beginPartLocked must leave the task as it was.
func TestBeginPartRestoresTaskWhenStateWriteFails(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 4)
	goodPath := settings.Config.Server.DatabaseV2.Path
	settings.Config.Server.DatabaseV2.Path = filepath.Join(root, "missing-dir", "filebrowser.sqlite")
	if _, err := m.Next(env); err == nil {
		t.Fatal("expected the state write to fail")
	}
	settings.Config.Server.DatabaseV2.Path = goodPath
	if st := m.Status(); st.State != StateIdle {
		t.Fatalf("the task must be back to idle after a failed start, got %s", st.State)
	}
	if _, err := m.Next(env); err != nil {
		t.Fatalf("Next must work again once the state can be written: %v", err)
	}
	waitFor(t, m, StateReady)
}

// Cancel must work when the source or directory no longer resolves, otherwise
// the single task slot stays occupied and Start answers 409 forever.
func TestCancelWorksWhenSourceIsGone(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 4)
	if err := m.Cancel(Env{}); err != nil {
		t.Fatalf("cancel with an unresolvable source must succeed: %v", err)
	}
	if st := m.Status(); st.State != StateNone {
		t.Fatalf("the task must be gone, got %s", st.State)
	}
	if _, err := os.Stat(statePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the state file must be removed, got %v", err)
	}
	// Without an env the files could not be cleaned up; that is logged only.
	manifest := filepath.Join(root, "relay", "model.bin.manifest.json")
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("the manifest is expected to be left in place: %v", err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	startTask(t, m, env, u, 4) // the slot is free again
}

// An upstream that sends the headers and then stalls must not hang the part
// forever: the attempt is abandoned and retried like a dropped connection.
func TestStalledBodyIsRetriedThenFails(t *testing.T) {
	fastBackoff(t)
	saved := readStallTimeout
	readStallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { readStallTimeout = saved })
	const size = 4 << 20
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a, b int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b); err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, size))
		w.WriteHeader(http.StatusPartialContent)
		if b == 0 {
			_, _ = w.Write([]byte{0}) // probe
			return
		}
		attempts.Add(1)
		_, _ = w.Write(make([]byte, 64<<10))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // stall until the client gives up on this attempt
	}))
	t.Cleanup(srv.Close)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, &upstream{srv: srv}, 4)
	if _, err := m.Next(env); err != nil {
		t.Fatal(err)
	}
	st := waitFor(t, m, StateError)
	if st.Error == nil || !strings.Contains(*st.Error, "没有发送任何数据") {
		t.Fatalf("the stall must be reported, got %v", st.Error)
	}
	if st.Retries != MaxAutoRetries || attempts.Load() != int32(MaxAutoRetries+1) {
		t.Fatalf("every attempt must be retried: retries=%d attempts=%d", st.Retries, attempts.Load())
	}
}

// A link swap is for an expired signature on the same file, not for a new one.
func TestChangeURLRejectsChangedFile(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 4)
	u.setETag(`"etag-v2"`)
	var re *Error
	err := m.ChangeURL(context.Background(), u.srv.URL+"/moved.bin", nil, false, env)
	if !errors.As(err, &re) || re.Status != 422 || !strings.Contains(re.Message, "ETag 不同") {
		t.Fatalf("a changed ETag must be refused with 422, got %v", err)
	}
	u.setETag(`"etag-v1"`)
	if err := m.ChangeURL(context.Background(), u.srv.URL+"/moved.bin", nil, false, env); err != nil {
		t.Fatalf("the same file under a new link must be accepted: %v", err)
	}
}

// Overflowing chunkSizeMB / reserveMB, and an absurd upstream size, must be
// refused instead of reaching totalParts/make as 0 or a negative number.
func TestStartRefusesOverflowingInput(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	for _, tc := range []struct{ chunk, reserve int }{{1 << 44, 0}, {0, 1 << 44}, {(1 << 44) - 1, 0}, {1 << 43, 0}} {
		_, err := m.Start(context.Background(), StartOptions{
			URL: u.srv.URL + "/x.bin", Source: "src", Dir: "/relay", ChunkSizeMB: tc.chunk, ReserveMB: tc.reserve, Env: env,
		})
		var re *Error
		if !errors.As(err, &re) || re.Status != 400 {
			t.Fatalf("chunk=%d reserve=%d must be a 400, got %v", tc.chunk, tc.reserve, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-0/9223372036854775807")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{0})
	}))
	t.Cleanup(srv.Close)
	_, err := m.Start(context.Background(), StartOptions{URL: srv.URL + "/x.bin", Source: "src", Dir: "/relay", Env: env})
	var re *Error
	if !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("an absurd upstream size must be a 400, got %v", err)
	}
	if st := m.Status(); st.State != StateNone {
		t.Fatalf("no task must exist, got %s", st.State)
	}
}

// .part0000 would index Hashes[-1]; a symlinked part would be read (and with
// deleteParts removed) through to its target. Both are refused up front.
func TestMergeRefusesBogusParts(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 2<<20)
	parts, _ := writeParts(t, root, "m.bin", data, 1<<20)
	dir := filepath.Join(root, "merge")
	if err := os.WriteFile(filepath.Join(dir, "m.bin.part0000"), []byte("bogus"), 0o644); err != nil {
		t.Fatal(err)
	}
	var re *Error
	if _, err := m.Merge(mergeOpts(idx, []string{"m.bin.part0000", "m.bin.part0001"})); !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf(".part0000 must be a 400, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "m.bin.part0002")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "secret.txt"), filepath.Join(dir, "m.bin.part0002")); err != nil {
		t.Fatal(err)
	}
	_, err := m.Merge(mergeOpts(idx, parts))
	if !errors.As(err, &re) || re.Status != 400 || !strings.Contains(re.Message, "普通文件") {
		t.Fatalf("a symlinked part must be a 400 naming a regular file, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "m.bin")); err == nil {
		t.Fatal("no output must exist")
	}
}

// A file created at the output path while the merge runs must not be clobbered
// by the final rename.
func TestMergeRefusesOutputCreatedDuringMerge(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 384<<20) // big enough that the merge is still running below
	parts, _ := writeParts(t, root, "big.bin", data, 192<<20)
	res, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "merge", "big.bin")
	if err := os.WriteFile(out, []byte("UNRELATED"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := waitMerge(t, m, res.ID)
	if st.State != MergeError || st.Error == nil || !strings.Contains(*st.Error, "合并期间被创建") {
		t.Fatalf("the merge must refuse to overwrite, got %+v", st)
	}
	if got, _ := os.ReadFile(out); string(got) != "UNRELATED" {
		t.Fatalf("the unrelated file must be untouched, got %q", got)
	}
}

// Custom headers (they may carry API keys) must not follow a redirect to
// another host; the relay's own headers must.
func TestCheckRedirectDropsCustomHeadersCrossHost(t *testing.T) {
	first, _ := http.NewRequest(http.MethodGet, "https://cdn.example/file", nil)
	first.Header.Set("Range", "bytes=0-0")
	first.Header.Set("User-Agent", userAgent)
	first.Header.Set("X-Api-Key", "secret")
	next, _ := http.NewRequest(http.MethodGet, "https://attacker.example/file", nil)
	next.Header = first.Header.Clone() // net/http copies the headers before calling CheckRedirect
	if err := checkRedirect(next, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("X-Api-Key") != "" {
		t.Fatal("a custom header must not follow a cross-host redirect")
	}
	if next.Header.Get("Range") != "bytes=0-0" || next.Header.Get("User-Agent") != userAgent {
		t.Fatal("the relay's own headers must survive the redirect")
	}
	same, _ := http.NewRequest(http.MethodGet, "https://cdn.example/other", nil)
	same.Header = first.Header.Clone()
	if err := checkRedirect(same, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if same.Header.Get("X-Api-Key") != "secret" {
		t.Fatal("a redirect within the same host keeps the custom headers")
	}
}

// A planted symlink at the predictable .tmp name must not be resumed from or
// appended to through the link.
func TestDownloadDoesNotFollowPlantedTmpSymlink(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 4)
	victim := filepath.Join(root, "elsewhere", "important.doc")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("important"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "relay"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "relay", "model.bin.part0001.tmp")
	if err := os.Symlink(filepath.Join("..", "elsewhere", "important.doc"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Next(env); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, StateReady)
	if got, _ := os.ReadFile(victim); string(got) != "important" {
		t.Fatalf("the symlink target must be untouched, got %q", got)
	}
	if fi, err := os.Lstat(filepath.Join(root, "relay", "model.bin.part0001")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the part must be a regular file: %v %v", fi, err)
	}
}

// The progress counter must restart from zero when a retry restarts the part
// from byte 0 (416 after a partial download), instead of counting the bytes
// that were just discarded.
func TestProgressResetsWhenARetryRestartsFromZero(t *testing.T) {
	fastBackoff(t)
	const size = 4 << 20
	var m *Manager
	var n atomic.Int32
	var progressAtRestart atomic.Int64
	progressAtRestart.Store(-1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a, b int64
		_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b)
		w.Header().Set("ETag", `"e"`)
		if b == 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte{0})
			return
		}
		switch n.Add(1) {
		case 1: // a MiB, then the connection drops
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(make([]byte, 1<<20))
			panic(http.ErrAbortHandler)
		case 2: // the resumed request is rejected: the .tmp is dropped
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		default:
			progressAtRestart.Store(m.progress.Load())
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(make([]byte, b-a+1))
		}
	}))
	t.Cleanup(srv.Close)
	var idx *fakeIndex
	m, idx, _ = newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, &upstream{srv: srv}, 4)
	if _, err := m.Next(env); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, StateReady)
	if got := progressAtRestart.Load(); got != 0 {
		t.Fatalf("progress must restart from 0 when the .tmp was discarded, got %d", got)
	}
}

// Status() must keep answering while Start or ChangeURL probe a slow upstream:
// the probes are network round trips and run outside m.mu.
func TestStatusDoesNotBlockDuringProbe(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Range", "bytes 0-0/4194304")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{0})
	}))
	t.Cleanup(srv.Close)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	statusWithin := func() bool {
		done := make(chan struct{})
		go func() {
			m.Status()
			close(done)
		}()
		select {
		case <-done:
			return true
		case <-time.After(500 * time.Millisecond):
			return false
		}
	}

	startDone := make(chan error, 1)
	go func() {
		_, err := m.Start(context.Background(), StartOptions{URL: srv.URL + "/x.bin", Source: "src", Dir: "/relay", Env: env})
		startDone <- err
	}()
	time.Sleep(100 * time.Millisecond) // the probe is now parked on release
	if !statusWithin() {
		t.Fatal("Status() must answer while Start probes the upstream")
	}
	close(release)
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}

	release = make(chan struct{})
	urlDone := make(chan error, 1)
	go func() { urlDone <- m.ChangeURL(context.Background(), srv.URL+"/y.bin", nil, false, env) }()
	time.Sleep(100 * time.Millisecond)
	if !statusWithin() {
		t.Fatal("Status() must answer while ChangeURL probes the upstream")
	}
	close(release)
	if err := <-urlDone; err != nil {
		t.Fatal(err)
	}
}
