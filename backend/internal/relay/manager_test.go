package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gtsteffaniak/filebrowser/backend/pkg/settings"
)

// fakeIndex maps index paths under a temp root so the state machine can run
// without a real indexing.Index.
type fakeIndex struct{ root string }

func (f *fakeIndex) GetRealPathForMutation(_, indexPath string) (string, error) {
	return filepath.Join(f.root, filepath.FromSlash(indexPath)), nil
}

func (f *fakeIndex) RefreshDirectory(string, bool) error { return nil }

// abortSpec makes the upstream send `send` bytes of a response and then drop
// the connection, `times` times, for requests whose range starts at a byte.
type abortSpec struct {
	times int
	send  int64
}

// upstream is a Range-capable test server with failure injection.
type upstream struct {
	srv         *httptest.Server
	data        []byte
	ignoreRange bool

	mu    sync.Mutex
	etag  string
	abort map[int64]abortSpec
	// abortAll applies to every ranged request regardless of start byte, so a
	// test can keep failing across resumed attempts.
	abortAll abortSpec
	seen     []string // every Range header, in order
}

func newUpstream(t *testing.T, size int) *upstream {
	t.Helper()
	u := &upstream{data: make([]byte, size), etag: `"etag-v1"`, abort: map[int64]abortSpec{}}
	for i := range u.data {
		u.data[i] = byte(i*7 + 3)
	}
	u.srv = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) setETag(etag string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.etag = etag
}

func (u *upstream) setAbort(start int64, spec abortSpec) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if spec.times <= 0 {
		delete(u.abort, start)
		return
	}
	u.abort[start] = spec
}

func (u *upstream) setAbortAll(spec abortSpec) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.abortAll = spec
}

func (u *upstream) rangesSeen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string{}, u.seen...)
}

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	rng := r.Header.Get("Range")
	var a, b int64
	if rng != "" {
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &a, &b); err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
	}
	u.mu.Lock()
	u.seen = append(u.seen, rng)
	etag := u.etag
	doAbort := false
	var send int64
	if spec, ok := u.abort[a]; ok && spec.times > 0 {
		spec.times--
		u.abort[a] = spec
		doAbort, send = true, spec.send
	} else if spec := u.abortAll; spec.times > 0 {
		spec.times--
		u.abortAll = spec
		doAbort, send = true, spec.send
	}
	u.mu.Unlock()

	if u.ignoreRange || rng == "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(u.data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(u.data)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(u.data)))
	w.WriteHeader(http.StatusPartialContent)
	if doAbort {
		_, _ = w.Write(u.data[a : a+send])
		panic(http.ErrAbortHandler)
	}
	_, _ = w.Write(u.data[a : b+1])
}

func newTestManager(t *testing.T) (*Manager, *fakeIndex, string) {
	t.Helper()
	dir := t.TempDir()
	settings.Config.Server.DatabaseV2.Path = filepath.Join(dir, "filebrowser.sqlite")
	m, err := newManager(context.Background(), &http.Client{}) // plain client: the test server is loopback
	if err != nil {
		t.Fatalf("newManager: %v", err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	return m, &fakeIndex{root: dir}, dir
}

// fastBackoff shortens the D-02 delays so retry paths finish quickly.
func fastBackoff(t *testing.T) {
	t.Helper()
	saved := retryBackoff
	retryBackoff = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { retryBackoff = saved })
}

func waitFor(t *testing.T, m *Manager, want State) *Status {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st := m.Status()
		if st.State == want {
			return st
		}
		if st.State == StateError && want != StateError {
			t.Fatalf("unexpected error state: %v", *st.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for state %s (now %s)", want, m.Status().State)
	return nil
}

func sha(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func (m *Manager) snapshotTask() *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task == nil {
		return nil
	}
	c := *m.task
	return &c
}

func startTask(t *testing.T, m *Manager, env Env, u *upstream, chunkMB int) {
	t.Helper()
	if _, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/model.bin", Source: "src", Dir: "/relay", ChunkSizeMB: chunkMB, Env: env,
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
}

// TestFullFlow is the T1 scenario: a 10 MB file in 3 MB parts, downloaded and
// confirmed one by one until finished. Every part hash must match the
// corresponding byte range of the source.
func TestFullFlow(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 10<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}

	res, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/model.bin", Source: "src", Dir: "/relay", ChunkSizeMB: 3, Env: env,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if res.Total != 4 || res.Chunk != 3<<20 || res.State != StateIdle {
		t.Fatalf("unexpected start result: %+v", res)
	}
	if _, statErr := os.Stat(filepath.Join(root, "relay", "model.bin.manifest.json")); statErr != nil {
		t.Fatalf("manifest must exist after start: %v", statErr)
	}

	task := m.snapshotTask()
	for part := 1; part <= 4; part++ {
		// Confirm(startNext) already started parts 2..4; only part 1 needs Next.
		if part == 1 {
			if _, nextErr := m.Next(env); nextErr != nil {
				t.Fatalf("next %d: %v", part, nextErr)
			}
		}
		st := waitFor(t, m, StateReady)
		if st.Current != part {
			t.Fatalf("current = %d, want %d", st.Current, part)
		}
		s, e := task.PartRange(part)
		want := sha(u.data[s : e+1])
		if st.CurrentPart.SHA256 == nil || *st.CurrentPart.SHA256 != want {
			t.Fatalf("part %d hash = %v, want %s", part, st.CurrentPart.SHA256, want)
		}
		onDisk, readErr := os.ReadFile(filepath.Join(root, "relay", fmt.Sprintf("model.bin.part%04d", part)))
		if readErr != nil {
			t.Fatalf("part file missing: %v", readErr)
		}
		if sha(onDisk) != want {
			t.Fatalf("part %d on disk differs from source range", part)
		}
		if _, statErr := os.Stat(filepath.Join(root, "relay", fmt.Sprintf("model.bin.part%04d.tmp", part))); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf(".tmp must be gone after rename: %v", statErr)
		}
		cr, confirmErr := m.Confirm(part < 4, env)
		if confirmErr != nil {
			t.Fatalf("confirm %d: %v", part, confirmErr)
		}
		if part < 4 && cr.State != StateDownloading {
			t.Fatalf("confirm with startNext must download the next part, got %s", cr.State)
		}
		if _, statErr := os.Stat(filepath.Join(root, "relay", fmt.Sprintf("model.bin.part%04d", part))); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("confirmed part must be deleted: %v", statErr)
		}
	}
	st := waitFor(t, m, StateFinished)
	if len(st.Confirmed) != 4 {
		t.Fatalf("confirmed = %v", st.Confirmed)
	}
	for i, h := range st.Hashes {
		s, e := task.PartRange(i + 1)
		if h == nil || *h != sha(u.data[s:e+1]) {
			t.Fatalf("hash %d mismatch", i)
		}
	}
	mf, err := loadManifest(filepath.Join(root, "relay"), "model.bin")
	if err != nil || mf == nil || len(mf.Hashes) != 4 || mf.Hashes[3] == nil {
		t.Fatalf("manifest wrong: %v %+v", err, mf)
	}
	if st.URLHost == "" || strings.Contains(fmt.Sprintf("%+v", st), u.srv.URL) {
		t.Fatalf("status leaked the URL: %+v", st)
	}
}

// TestResumeAfterDisconnect is T13: the upstream drops the connection mid-part;
// the automatic retry resumes from the bytes already on disk instead of
// restarting the part, and the final hash is still correct.
func TestResumeAfterDisconnect(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 6<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 3)

	u.setAbort(0, abortSpec{times: 1, send: 1 << 20})
	if _, err := m.Next(env); err != nil {
		t.Fatalf("next: %v", err)
	}
	st := waitFor(t, m, StateReady)
	want := sha(u.data[0 : 3<<20])
	if st.CurrentPart.SHA256 == nil || *st.CurrentPart.SHA256 != want {
		t.Fatalf("resumed part hash mismatch")
	}
	ranges := u.rangesSeen()
	if len(ranges) < 3 {
		t.Fatalf("expected probe + retry, ranges=%v", ranges)
	}
	if ranges[0] != "bytes=0-0" || ranges[1] != "bytes=0-3145727" {
		t.Fatalf("unexpected first requests: %v", ranges[:2])
	}
	if ranges[2] != "bytes=1048576-3145727" {
		t.Fatalf("retry must resume at 1 MB, got %s", ranges[2])
	}
	if _, err := os.Stat(filepath.Join(root, "relay", "model.bin.part0001")); err != nil {
		t.Fatalf("part missing: %v", err)
	}
}

// TestETagChangeIsFatal checks D-01: a changed ETag ends in error without
// reading the body, and never triggers a retry.
func TestETagChangeIsFatal(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 2<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 1)
	u.setETag(`"etag-v2"`)
	if _, err := m.Next(env); err != nil {
		t.Fatalf("next: %v", err)
	}
	st := waitFor(t, m, StateError)
	if !strings.Contains(*st.Error, "ETag") {
		t.Fatalf("expected ETag error, got %v", *st.Error)
	}
	if got := len(u.rangesSeen()); got != 2 { // probe + one attempt, no retries
		t.Fatalf("ETag change must not be retried, saw %d ranges", got)
	}
}

// TestRetryAfterError resumes from the kept .tmp after the automatic retries
// are exhausted (FR-13 / FR-18 / D-02). Each attempt adds to the .tmp, so
// after the first attempt plus MaxAutoRetries the file holds 4 x 256 KB.
func TestRetryAfterError(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 4)

	u.setAbortAll(abortSpec{times: 10, send: 256 << 10})
	if _, err := m.Next(env); err != nil {
		t.Fatalf("next: %v", err)
	}
	st := waitFor(t, m, StateError)
	if st.Retries != MaxAutoRetries {
		t.Fatalf("retries = %d, want %d", st.Retries, MaxAutoRetries)
	}
	if got := len(u.rangesSeen()); got != 1+1+MaxAutoRetries {
		t.Fatalf("expected probe + %d attempts, saw %d ranges", 1+MaxAutoRetries, got-1)
	}
	tmp := filepath.Join(root, "relay", "model.bin.part0001.tmp")
	if info, err := os.Stat(tmp); err != nil || info.Size() != 4*(256<<10) {
		t.Fatalf(".tmp must hold the 1 MB fetched across attempts, got %v (%d bytes)", err, infoSize(info))
	}

	u.setAbortAll(abortSpec{})
	before := len(u.rangesSeen())
	if _, err := m.Retry(0, env); err != nil {
		t.Fatalf("retry: %v", err)
	}
	st = waitFor(t, m, StateReady)
	if ranges := u.rangesSeen(); len(ranges) <= before || ranges[before] != "bytes=1048576-4194303" {
		t.Fatalf("manual retry must resume at 1 MB, got %v", ranges[before:])
	}
	if st.CurrentPart.SHA256 == nil || *st.CurrentPart.SHA256 != sha(u.data) {
		t.Fatalf("hash after manual retry mismatch")
	}
}

func infoSize(info os.FileInfo) int64 {
	if info == nil {
		return -1
	}
	return info.Size()
}

// TestStartRejectsUpstreamWithoutRange is T4: error out, leave nothing behind.
func TestStartRejectsUpstreamWithoutRange(t *testing.T) {
	u := newUpstream(t, 1<<20)
	u.ignoreRange = true
	m, idx, root := newTestManager(t)
	_, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/model.bin", Source: "src", Dir: "/relay", Env: Env{Idx: idx, UserScope: "/"},
	})
	var re *Error
	if !errors.As(err, &re) || re.Status != 422 {
		t.Fatalf("expected 422, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "relay")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory must not be created on probe failure: %v", err)
	}
	if m.Status().State != StateNone {
		t.Fatalf("no task must exist after a failed start")
	}
}

// TestDryRunWritesNothing covers the FR-04 preview.
func TestDryRunWritesNothing(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	res, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/model.bin", Source: "src", Dir: "/relay", DryRun: true, Env: Env{Idx: idx, UserScope: "/"},
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if res.State != "preview" || res.Total != 1 || res.Chunk != 4<<20 {
		t.Fatalf("preview result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(root, "relay")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run must not create the directory")
	}
	if _, err := os.Stat(statePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run must not write state")
	}
	if m.Status().State != StateNone {
		t.Fatalf("dry run must not create a task")
	}
}

// TestSingleTaskAndNameClash cover the 409 cases (todo.md section 10, D-05).
func TestSingleTaskAndNameClash(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	if _, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/a.bin", Source: "src", Dir: "/relay", Name: "same.bin", Env: env,
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	_, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/b.bin", Source: "src", Dir: "/relay", Name: "same.bin", Env: env,
	})
	var re *Error
	if !errors.As(err, &re) || re.Status != 409 {
		t.Fatalf("second task must be 409, got %v", err)
	}
	if cancelErr := m.Cancel(env); cancelErr != nil {
		t.Fatalf("cancel: %v", cancelErr)
	}
	if writeErr := os.WriteFile(filepath.Join(root, "relay", "same.bin.manifest.json"), []byte("{}"), 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	_, err = m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/b.bin", Source: "src", Dir: "/relay", Name: "same.bin", Env: env,
	})
	if !errors.As(err, &re) || re.Status != 409 {
		t.Fatalf("name clash must be 409, got %v", err)
	}
}

// TestRestartRecovery simulates a crash mid-download (T3 / FR-31): the
// download keeps failing, the process is stopped while it is still
// "downloading", and a fresh manager restores it as error; Retry then resumes
// from the .tmp that was left on disk.
func TestRestartRecovery(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 2<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 2)

	u.setAbortAll(abortSpec{times: 1000, send: 256 << 10})
	if _, err := m.Next(env); err != nil {
		t.Fatalf("next: %v", err)
	}
	// Wait until at least one failed attempt has written part of the .tmp.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.Status().DownloadedBytes >= 256<<10 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := m.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	tmpLen := m.progress.Load()
	if st := m.Status(); st.State != StateDownloading || tmpLen <= 0 || tmpLen >= 2<<20 {
		t.Fatalf("expected a partially downloaded part before restart, state=%s tmp=%d", st.State, tmpLen)
	}

	m2, err := newManager(context.Background(), &http.Client{})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	t.Cleanup(func() { _ = m2.Close(context.Background()) })
	st := m2.Status()
	if st.State != StateError || st.Error == nil || st.Name != "model.bin" || st.Total != 1 {
		t.Fatalf("interrupted download must be restored as error: %+v", st)
	}

	u.setAbortAll(abortSpec{})
	before := len(u.rangesSeen())
	if _, err := m2.Retry(0, env); err != nil {
		t.Fatalf("retry after restart: %v", err)
	}
	st = waitFor(t, m2, StateReady)
	if ranges := u.rangesSeen(); len(ranges) <= before || !strings.HasPrefix(ranges[before], fmt.Sprintf("bytes=%d-", tmpLen)) {
		t.Fatalf("retry after restart must resume at %d bytes, got %v", tmpLen, ranges[before:])
	}
	if st.CurrentPart.SHA256 == nil || *st.CurrentPart.SHA256 != sha(u.data) {
		t.Fatalf("hash after restart-retry mismatch")
	}
}

// TestRedownloadConfirmedPart covers FR-17: a confirmed part can be fetched
// again in idle, and confirming it returns to the original position.
func TestRedownloadConfirmedPart(t *testing.T) {
	fastBackoff(t)
	u := newUpstream(t, 4<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 2)

	if _, err := m.Next(env); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, StateReady)
	if _, err := m.Confirm(false, env); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.State != StateIdle || st.Current != 2 {
		t.Fatalf("after confirm: %s current=%d", st.State, st.Current)
	}
	if _, err := m.Retry(1, env); err != nil {
		t.Fatalf("redownload: %v", err)
	}
	st := waitFor(t, m, StateReady)
	if st.Current != 1 || st.ResumeCurrent != 2 {
		t.Fatalf("redownload state: current=%d resume=%d", st.Current, st.ResumeCurrent)
	}
	cr, err := m.Confirm(true, env)
	if err != nil {
		t.Fatal(err)
	}
	if cr.State != StateIdle || cr.Current != 2 {
		t.Fatalf("confirming a redownload must return to idle at part 2, got %s/%d", cr.State, cr.Current)
	}
	if _, err := m.Retry(2, env); err == nil {
		t.Fatalf("part 2 is not confirmed and must not be re-downloadable")
	}
}

// TestCancelCleansUp covers FR-14.
func TestCancelCleansUp(t *testing.T) {
	u := newUpstream(t, 6<<20)
	m, idx, root := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 2)
	if _, err := m.Next(env); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, StateReady)
	if err := m.Cancel(env); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "relay"))
	if len(entries) != 0 {
		t.Fatalf("relay dir must be empty after cancel, got %d entries", len(entries))
	}
	if _, err := os.Stat(statePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state file must be removed")
	}
	if m.Status().State != StateNone {
		t.Fatalf("status must be none after cancel")
	}
}

// TestChangeURLChecksSize covers FR-16.
func TestChangeURLChecksSize(t *testing.T) {
	u := newUpstream(t, 4<<20)
	other := newUpstream(t, 5<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	startTask(t, m, env, u, 2)
	if err := m.ChangeURL(context.Background(), other.srv.URL+"/model.bin", nil, false, env); err == nil {
		t.Fatalf("size mismatch must be rejected")
	}
	if err := m.ChangeURL(context.Background(), u.srv.URL+"/moved.bin", nil, false, env); err != nil {
		t.Fatalf("same size must be accepted: %v", err)
	}
	if st := m.Status(); st.URLHost == "" {
		t.Fatalf("host should be reported")
	}
}

// TestDiskSpaceGuard covers FR-05 and D-06.
func TestDiskSpaceGuard(t *testing.T) {
	u := newUpstream(t, 4<<20)
	m, idx, _ := newTestManager(t)
	env := Env{Idx: idx, UserScope: "/"}
	// FR-05: a manual chunk larger than usable space is refused at start.
	_, err := m.Start(context.Background(), StartOptions{
		URL: u.srv.URL + "/model.bin", Source: "src", Dir: "/relay", ChunkSizeMB: 2, ReserveMB: 1 << 20, Env: env,
	})
	var re *Error
	if !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("oversized manual chunk must be 400, got %v", err)
	}
	startTask(t, m, env, u, 2)
	// D-06: a huge reserve blocks the per-part start and leaves the task idle.
	m.mu.Lock()
	m.task.ReserveBytes = 1 << 50
	m.mu.Unlock()
	_, err = m.Next(env)
	if !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("next must refuse when space is short, got %v", err)
	}
	if st := m.Status(); st.State != StateIdle {
		t.Fatalf("state must stay idle, got %s", st.State)
	}
}
