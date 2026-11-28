package relay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeParts splits data into chunk-sized parts named base.partNNNN under
// root/merge, writes a matching manifest, and returns the part names.
func writeParts(t *testing.T, root, base string, data []byte, chunk int) ([]string, *Manifest) {
	t.Helper()
	dir := filepath.Join(root, "merge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	var hashes []*string
	for i, start := 0, 0; start < len(data); i, start = i+1, start+chunk {
		end := start + chunk
		if end > len(data) {
			end = len(data)
		}
		name := base + partNameSuffix(i+1)
		if err := os.WriteFile(filepath.Join(dir, name), data[start:end], 0o644); err != nil {
			t.Fatal(err)
		}
		h := sha(data[start:end])
		names = append(names, name)
		hashes = append(hashes, &h)
	}
	task := &Task{Name: base, Size: int64(len(data)), Chunk: int64(chunk), Total: len(names), Hashes: hashes, StartedAt: time.Now()}
	if err := task.writeManifest(dir); err != nil {
		t.Fatal(err)
	}
	return names, task.Manifest()
}

func partNameSuffix(i int) string { return fmt.Sprintf(partSuffixFmt, i) }

func waitMerge(t *testing.T, m *Manager, id string) *MergeStatus {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, err := m.MergeStatus(id, mergeUser)
		if err != nil {
			t.Fatalf("merge status: %v", err)
		}
		if st.State != MergeRunning {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("merge %s did not finish", id)
	return nil
}

func newMergeManager(t *testing.T) (*Manager, *fakeIndex, string) {
	t.Helper()
	m, idx, root := newTestManager(t)
	return m, idx, root
}

// mergeUser is whoever starts every merge in these tests; only that user may
// read the job back (MergeStatus).
const mergeUser = "tester"

func mergeOpts(idx *fakeIndex, parts []string) MergeOptions {
	return MergeOptions{Source: "src", Dir: "/merge", Parts: parts, Username: mergeUser, Env: Env{Idx: idx, UserScope: "/"}}
}

func TestMergeHappyPath(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 5<<20)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}
	parts, _ := writeParts(t, root, "model.bin", data, 2<<20)
	if len(parts) != 3 {
		t.Fatalf("expected 3 parts, got %d", len(parts))
	}

	res, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if res.State != MergeRunning || res.TotalParts != 3 || res.TotalBytes != int64(len(data)) || res.OutputName != "model.bin" {
		t.Fatalf("initial status: %+v", res)
	}
	st := waitMerge(t, m, res.ID)
	if st.State != MergeDone || st.VerifiedParts != 3 || st.ProcessedBytes != int64(len(data)) || st.Percent != 100 {
		t.Fatalf("final status: %+v", st)
	}
	out, err := os.ReadFile(filepath.Join(root, "merge", "model.bin"))
	if err != nil {
		t.Fatalf("output missing: %v", err)
	}
	if sha(out) != sha(data) {
		t.Fatalf("merged output differs from the source data")
	}
	// No temp file left; parts untouched; manifest kept.
	dir := filepath.Join(root, "merge")
	if _, err := os.Stat(filepath.Join(dir, "model.bin"+mergingSuffix)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".merging must be removed after success: %v", err)
	}
	for _, p := range parts {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("part %s must remain without deleteParts: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "model.bin.manifest.json")); err != nil {
		t.Fatalf("manifest must remain: %v", err)
	}
	// The status stays readable until the next merge.
	if again, err := m.MergeStatus(res.ID, mergeUser); err != nil || again.State != MergeDone {
		t.Fatalf("status after done: %v %+v", err, again)
	}
	// Someone else must not read it.
	var re *Error
	if _, err := m.MergeStatus(res.ID, "someone else"); !errors.As(err, &re) || re.Status != 403 {
		t.Fatalf("another user reading the status should be 403, got %v", err)
	}
}

func TestMergeDeletePartsAndDeleteWhileMerging(t *testing.T) {
	data := make([]byte, 3<<20)
	for i := range data {
		data[i] = byte(i)
	}
	for _, tc := range []struct {
		name               string
		deleteParts        bool
		deleteWhileMerging bool
	}{
		{"deleteParts", true, false},
		{"deleteWhileMerging", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, idx, root := newMergeManager(t)
			parts, _ := writeParts(t, root, "m.bin", data, 1<<20)
			o := mergeOpts(idx, parts)
			o.DeleteParts, o.DeleteWhileMerging = tc.deleteParts, tc.deleteWhileMerging
			res, err := m.Merge(o)
			if err != nil {
				t.Fatalf("merge: %v", err)
			}
			if st := waitMerge(t, m, res.ID); st.State != MergeDone {
				t.Fatalf("state %s: %v", st.State, *st.Error)
			}
			dir := filepath.Join(root, "merge")
			out, _ := os.ReadFile(filepath.Join(dir, "m.bin"))
			if sha(out) != sha(data) {
				t.Fatalf("output differs")
			}
			for _, p := range parts {
				if _, err := os.Stat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("part %s should be deleted: %v", p, err)
				}
			}
		})
	}
	// The two options are mutually exclusive at the handler; the manager
	// simply honours deleteWhileMerging first, which the above already covers.
}

func TestMergeRefusesMissingParts(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 4<<20), 1<<20)
	_, err := m.Merge(mergeOpts(idx, []string{parts[0], parts[2], parts[3]}))
	var re *Error
	if !errors.As(err, &re) || re.Status != 400 || !strings.Contains(re.Message, "0002") {
		t.Fatalf("expected 400 naming part 0002, got %v", err)
	}
	if _, err := m.MergeStatus("any", mergeUser); err == nil {
		t.Fatalf("no job must exist after a refused merge")
	}
	if _, err := os.Stat(filepath.Join(root, "merge", "m.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be written for a refused merge")
	}
	// Selecting from part 2 onwards is also a gap at 0001.
	if _, err := m.Merge(mergeOpts(idx, parts[1:])); !errors.As(err, &re) || !strings.Contains(re.Message, "0001") {
		t.Fatalf("expected gap at 0001, got %v", err)
	}
}

func TestMergeAbortsOnHashMismatch(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 3<<20)
	for i := range data {
		data[i] = byte(i * 3)
	}
	parts, _ := writeParts(t, root, "m.bin", data, 1<<20)
	// Corrupt the second part in place (same size, different bytes).
	p2 := filepath.Join(root, "merge", parts[1])
	bad := make([]byte, 1<<20)
	copy(bad, data[1<<20:2<<20])
	bad[12345] ^= 0xff
	if err := os.WriteFile(p2, bad, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	st := waitMerge(t, m, res.ID)
	if st.State != MergeError || st.Error == nil || !strings.Contains(*st.Error, "第 2 片") {
		t.Fatalf("expected an error naming part 2, got %+v", st)
	}
	if st.VerifiedParts != 1 {
		t.Fatalf("only part 1 should have verified, got %d", st.VerifiedParts)
	}
	dir := filepath.Join(root, "merge")
	if _, statErr := os.Stat(filepath.Join(dir, "m.bin")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("no output may be produced on mismatch: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "m.bin"+mergingSuffix)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf(".merging must be cleaned up on failure: %v", statErr)
	}
	for _, p := range parts {
		if _, statErr := os.Stat(filepath.Join(dir, p)); statErr != nil {
			t.Fatalf("part %s must be untouched after a failed merge: %v", p, statErr)
		}
	}
	// A later merge replaces the failed job's record.
	if writeErr := os.WriteFile(p2, data[1<<20:2<<20], 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	res2, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatalf("second merge: %v", err)
	}
	if st := waitMerge(t, m, res2.ID); st.State != MergeDone {
		t.Fatalf("retry after fixing the part should succeed, got %+v", st)
	}
}

func TestMergeWithoutManifestNeedsConfirmation(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 2<<20)
	parts, _ := writeParts(t, root, "m.bin", data, 1<<20)
	if err := os.Remove(filepath.Join(root, "merge", "m.bin.manifest.json")); err != nil {
		t.Fatal(err)
	}
	var re *Error
	if _, err := m.Merge(mergeOpts(idx, parts)); !errors.As(err, &re) || re.Status != 428 {
		t.Fatalf("expected 428 without manifest, got %v", err)
	}
	o := mergeOpts(idx, parts)
	o.SkipManifestCheck = true
	res, err := m.Merge(o)
	if err != nil {
		t.Fatalf("merge with skip: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone {
		t.Fatalf("state %s: %v", st.State, *st.Error)
	}
	out, _ := os.ReadFile(filepath.Join(root, "merge", "m.bin"))
	if sha(out) != sha(data) {
		t.Fatalf("output differs")
	}
}

func TestMergeRejectsDamagedManifest(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 2<<20), 1<<20)
	if err := os.WriteFile(filepath.Join(root, "merge", "m.bin.manifest.json"), []byte(`{"version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var re *Error
	if _, err := m.Merge(mergeOpts(idx, parts)); !errors.As(err, &re) || re.Status != 422 {
		t.Fatalf("expected 422 for a damaged manifest, got %v", err)
	}
	// Skipping the check does not bypass a manifest that is present but broken.
	o := mergeOpts(idx, parts)
	o.SkipManifestCheck = true
	if _, err := m.Merge(o); !errors.As(err, &re) || re.Status != 422 {
		t.Fatalf("skipManifestCheck must not override a broken manifest, got %v", err)
	}
}

func TestMergeRefusesExistingTargetAndBadNames(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 2<<20), 1<<20)
	dir := filepath.Join(root, "merge")
	if err := os.WriteFile(filepath.Join(dir, "existing.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var re *Error
	o := mergeOpts(idx, parts)
	o.OutputName = "existing.bin"
	if _, err := m.Merge(o); !errors.As(err, &re) || re.Status != 400 || !strings.Contains(re.Message, "已存在") {
		t.Fatalf("existing target must be refused, got %v", err)
	}
	o = mergeOpts(idx, parts)
	o.OutputName = "sub/dir/out.bin"
	if _, err := m.Merge(o); !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("output name with a path must be refused, got %v", err)
	}
	// An explicit, clean output name is honoured.
	o = mergeOpts(idx, parts)
	o.OutputName = "renamed.bin"
	res, err := m.Merge(o)
	if err != nil {
		t.Fatalf("merge with custom name: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone || st.OutputName != "renamed.bin" {
		t.Fatalf("custom output name not honoured: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "renamed.bin")); err != nil {
		t.Fatalf("renamed output missing: %v", err)
	}
}

func TestMergeRejectsMalformedPartLists(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 2<<20), 1<<20)
	cases := []struct {
		name  string
		parts []string
		want  string
	}{
		{"empty", nil, "没有选中分片"},
		{"not a part", []string{"m.bin"}, "不是分片文件"},
		{"mixed bases", []string{parts[0], "other.bin.part0002"}, "基础文件名不一致"},
		{"duplicate index", []string{parts[0], parts[0]}, "序号重复"},
		{"path separator", []string{parts[0] + "/x"}, "无效"},
	}
	var re *Error
	for _, c := range cases {
		_, err := m.Merge(mergeOpts(idx, c.parts))
		if !errors.As(err, &re) || re.Status != 400 || !strings.Contains(re.Message, c.want) {
			t.Errorf("%s: got %v, want 400 containing %q", c.name, err, c.want)
		}
	}
	// A listed part that does not exist on disk is a 404 after the gap check.
	if err := os.Remove(filepath.Join(root, "merge", parts[1])); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Merge(mergeOpts(idx, parts)); !errors.As(err, &re) || re.Status != 404 {
		t.Fatalf("missing part file should be 404, got %v", err)
	}
}

func TestMergeStatusUnknownID(t *testing.T) {
	m, _, _ := newMergeManager(t)
	var re *Error
	if _, err := m.MergeStatus("nope", mergeUser); !errors.As(err, &re) || re.Status != 404 {
		t.Fatalf("unknown id should be 404, got %v", err)
	}
}

func TestMergeClearsLeftoverMergingFile(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 2<<20), 1<<20)
	leftover := filepath.Join(root, "merge", "m.bin"+mergingSuffix)
	if err := os.WriteFile(leftover, []byte("garbage from an interrupted merge"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := m.Merge(mergeOpts(idx, parts))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone {
		t.Fatalf("leftover .merging must not block a merge: %+v", st)
	}
	out, _ := os.ReadFile(filepath.Join(root, "merge", "m.bin"))
	if len(out) != 2<<20 {
		t.Fatalf("output must be rebuilt from scratch, got %d bytes", len(out))
	}
}

func TestManagerRefusesWorkAfterClose(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 1<<20), 1<<20)
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	var re *Error
	if _, err := m.Merge(mergeOpts(idx, parts)); !errors.As(err, &re) || re.Status != 503 {
		t.Fatalf("merge after close should be 503, got %v", err)
	}
}

func TestMergeRefusesWhenDiskIsShort(t *testing.T) {
	m, idx, root := newMergeManager(t)
	parts, _ := writeParts(t, root, "m.bin", make([]byte, 2<<20), 1<<20)
	saved := freeSpace
	t.Cleanup(func() { freeSpace = saved })
	freeSpace = func(string) (uint64, error) { return 1 << 20, nil } // 1 MB free, 2 MB needed

	var re *Error
	if _, err := m.Merge(mergeOpts(idx, parts)); !errors.As(err, &re) || re.Status != 400 || !strings.Contains(re.Message, "磁盘空间不足") {
		t.Fatalf("short disk must be refused with 400, got %v", err)
	}
	if _, err := m.MergeStatus("any", mergeUser); err == nil {
		t.Fatalf("no job must exist")
	}
	// Deleting parts while merging avoids the up-front space requirement (FR-28).
	o := mergeOpts(idx, parts)
	o.DeleteWhileMerging = true
	res, err := m.Merge(o)
	if err != nil {
		t.Fatalf("merge with deleteWhileMerging: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone {
		t.Fatalf("state %s: %v", st.State, *st.Error)
	}
}

// TestMergeWithUnicodeAndSpacedPath covers the T10 path shape (Chinese and
// spaces) on this OS; the Windows-specific separators need a real Windows run.
func TestMergeWithUnicodeAndSpacedPath(t *testing.T) {
	m, idx, root := newMergeManager(t)
	data := make([]byte, 2<<20)
	for i := range data {
		data[i] = byte(i * 11)
	}
	base := "模型 v1.safetensors"
	parts, _ := writeParts(t, root, base, data, 1<<20)
	// Relocate into a folder whose name has Chinese characters and spaces.
	uniDir := filepath.Join(root, "模型 文件", "分片 目录")
	if err := os.MkdirAll(uniDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(parts, base+".manifest.json") {
		if err := os.Rename(filepath.Join(root, "merge", name), filepath.Join(uniDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	o := mergeOpts(idx, parts)
	o.Dir = "/模型 文件/分片 目录"
	res, err := m.Merge(o)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if st := waitMerge(t, m, res.ID); st.State != MergeDone {
		t.Fatalf("state %s: %v", st.State, *st.Error)
	}
	out, err := os.ReadFile(filepath.Join(uniDir, base))
	if err != nil || sha(out) != sha(data) {
		t.Fatalf("output wrong in unicode path: %v", err)
	}
}
