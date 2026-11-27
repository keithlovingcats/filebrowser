package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// heapInuse returns the in-use heap after a forced collection.
func heapInuse() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}

// TestStreamingMemoryFootprint backs the non-functional requirement that
// memory stays independent of the part size: a 64 MB part is downloaded and
// merged while the in-use heap grows by far less than one part. Reading a
// whole part into memory would show up here as a ~64 MB jump.
func TestStreamingMemoryFootprint(t *testing.T) {
	const part = 64 << 20
	data := make([]byte, 2*part)
	for i := range data {
		data[i] = byte(i)
	}
	up := newUpstream(t, 0)
	up.data = data
	up.srv = httptest.NewServer(http.HandlerFunc(up.serve))
	t.Cleanup(up.srv.Close)

	base := heapInuse()
	// Download part 1 through the real streaming path.
	m, idx, root := newTestManager(t)
	if _, err := m.Start(context.Background(), StartOptions{
		URL: up.srv.URL + "/big.bin", Source: "src", Dir: "/relay", ChunkSizeMB: part >> 20, ReserveMB: 0, Env: Env{Idx: idx, UserScope: "/"},
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := m.Next(Env{Idx: idx, UserScope: "/"}); err != nil {
		t.Fatalf("next: %v", err)
	}
	st := waitFor(t, m, StateReady)
	afterDownload := heapInuse()
	// Signed: the heap may legitimately shrink, which must not underflow.
	if grew := int64(afterDownload) - int64(base); grew > int64(part)/2 {
		t.Fatalf("download grew the heap by %s, more than half a part", humanBytes(grew))
	}
	_ = st

	// Merge two parts through the real streaming path.
	dir := filepath.Join(root, "merge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	parts := []string{fmt.Sprintf("big.bin.part%04d", 1), fmt.Sprintf("big.bin.part%04d", 2)}
	if err := os.WriteFile(filepath.Join(dir, parts[0]), data[:part], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, parts[1]), data[part:], 0o644); err != nil {
		t.Fatal(err)
	}
	task := &Task{Name: "big.bin", Size: int64(len(data)), Chunk: part, Total: 2, Hashes: []*string{ptr(sha(data[:part])), ptr(sha(data[part:]))}}
	if err := task.writeManifest(dir); err != nil {
		t.Fatal(err)
	}
	beforeMerge := heapInuse()
	res, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone {
		t.Fatalf("merge state %s: %v", st.State, *st.Error)
	}
	if grew := int64(heapInuse()) - int64(beforeMerge); grew > int64(part)/2 {
		t.Fatalf("merge grew the heap by %s, more than half a part", humanBytes(grew))
	}
	out, err := os.ReadFile(filepath.Join(dir, "big.bin"))
	if err != nil || len(out) != len(data) || sha(out) != sha(data) {
		t.Fatalf("merged output wrong: %v", err)
	}
}

func ptr(s string) *string { return &s }
