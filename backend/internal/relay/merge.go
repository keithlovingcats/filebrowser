package relay

import (
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gtsteffaniak/go-logger/logger"
)

// Merge job states.
const (
	MergeRunning = "running"
	MergeDone    = "done"
	MergeError   = "error"
)

const mergingSuffix = ".merging"

// MergeOptions is the input of Merge (todo.md 18.4 POST /api/relay/merge).
type MergeOptions struct {
	Source             string
	Dir                string
	Parts              []string
	OutputName         string
	DeleteParts        bool
	DeleteWhileMerging bool
	SkipManifestCheck  bool
	Username           string // whoever starts it; only that user may read its status
	Env                Env
}

// MergeStatus is the progress and result view of the single merge job.
type MergeStatus struct {
	ID             string  `json:"id"`
	State          string  `json:"state"`
	ProcessedBytes int64   `json:"processedBytes"`
	TotalBytes     int64   `json:"totalBytes"`
	Percent        float64 `json:"percent"`
	CurrentPart    int     `json:"currentPart"`
	VerifiedParts  int     `json:"verifiedParts"`
	TotalParts     int     `json:"totalParts"`
	OutputName     string  `json:"outputName"`
	Error          *string `json:"error"`
}

type mergePart struct {
	name  string
	index int
	size  int64
}

type mergeJob struct {
	id         string
	outputName string
	state      string
	processed  int64
	total      int64
	current    int
	verified   int
	totalParts int
	err        *string
	owner      string // username of the user who started the merge
	cancel     context.CancelFunc
	done       chan struct{}
}

func (j *mergeJob) status() *MergeStatus {
	st := &MergeStatus{
		ID: j.id, State: j.state, ProcessedBytes: j.processed, TotalBytes: j.total,
		CurrentPart: j.current, VerifiedParts: j.verified, TotalParts: j.totalParts, OutputName: j.outputName, Error: j.err,
	}
	if j.total > 0 {
		st.Percent = float64(j.processed) / float64(j.total) * 100
		if st.Percent > 100 {
			st.Percent = 100
		}
	}
	return st
}

// mergeRunner owns the single in-memory merge job (D-07: one at a time, result
// kept until the next merge or process restart).
type mergeRunner struct {
	mu  sync.Mutex
	job *mergeJob
}

// Merge validates the request synchronously and starts the merge in the
// background (todo.md 7.3). Everything that can be refused is refused before
// any byte is written.
func (m *Manager) Merge(o MergeOptions) (*MergeStatus, error) {
	parts, base, err := parseMergeParts(o.Parts)
	if err != nil {
		return nil, err
	}

	if m.closed.Load() {
		return nil, errf(503, "服务正在关闭")
	}
	runner := m.merges
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if runner.job != nil && runner.job.state == MergeRunning {
		return nil, errf(409, "已有一个合并在进行，请等它结束")
	}

	realDir, dirIndexPath, err := ResolveDir(o.Env.Idx, o.Env.UserScope, o.Dir)
	if err != nil {
		return nil, err
	}
	if o.OutputName == "" {
		o.OutputName = base
	} else if SanitizeFileName(o.OutputName) != o.OutputName || strings.ContainsAny(o.OutputName, `/\`) {
		return nil, errf(400, "输出文件名无效")
	}
	outputPath := filepath.Join(realDir, o.OutputName)
	if _, err := os.Stat(outputPath); err == nil {
		return nil, errf(400, "目标文件 %s 已存在，不覆盖；请先改名或删除它", o.OutputName)
	}

	// FR-21: parts must be present and numbered 1..N without gaps.
	var total int64
	var missing []string
	for i := 1; i <= parts[len(parts)-1].index; i++ {
		if !hasPart(parts, i) {
			missing = append(missing, fmt.Sprintf("%04d", i))
		}
	}
	if len(missing) > 0 {
		return nil, errf(400, "缺少分片：%s", strings.Join(missing, ", "))
	}
	for i := range parts {
		// Lstat: a part must be a regular file. A symlink would be read (and,
		// with deleteParts, removed) through to whatever it points at, which is
		// a way around per-path access rules the normal download path enforces.
		info, err := os.Lstat(filepath.Join(realDir, parts[i].name))
		if err != nil {
			return nil, errf(404, "分片 %s 不存在", parts[i].name)
		}
		if !info.Mode().IsRegular() {
			return nil, errf(400, "分片 %s 不是普通文件", parts[i].name)
		}
		if info.Size() == 0 {
			return nil, errf(400, "分片 %s 是空文件", parts[i].name)
		}
		parts[i].size = info.Size()
		total += info.Size()
	}

	// FR-22: use the manifest when present; without one the caller must opt in.
	var mf *Manifest
	if existing, err := loadManifest(realDir, base); err != nil {
		return nil, errf(422, "%v", err)
	} else if existing != nil {
		if existing.Total != len(parts) {
			return nil, errf(422, "manifest 记录 %d 片，但选中了 %d 片", existing.Total, len(parts))
		}
		mf = existing
	} else if !o.SkipManifestCheck {
		return nil, errf(428, "没有找到 %s.manifest.json，无法逐片校验；确认要继续请带上 skipManifestCheck", base)
	}

	// FR-27: merging needs room for the whole output unless parts are dropped
	// as they are consumed.
	if !o.DeleteWhileMerging {
		free, err := freeSpace(realDir)
		if err != nil {
			return nil, errf(500, "%v", err)
		}
		if int64(free) < total {
			return nil, errf(400, "磁盘空间不足：合并需要 %s，剩余 %s；可改用边合并边删除", humanBytes(total), humanBytes(int64(free)))
		}
	}

	id := randomID()
	ctx, cancel := context.WithCancel(m.ctx)
	job := &mergeJob{
		id: id, outputName: o.OutputName, state: MergeRunning, total: total,
		totalParts: len(parts), cancel: cancel, done: make(chan struct{}), owner: o.Username,
	}
	// Replace the previous finished/failed job's record. Its goroutine is
	// awaited WITHOUT runner.mu: its deferred recoverMergePanic takes the same
	// lock, so waiting with the lock held would deadlock every merge endpoint
	// if it panicked after leaving MergeRunning.
	if runner.job != nil && runner.job.state != MergeRunning && runner.job.done != nil {
		done := runner.job.done
		runner.mu.Unlock()
		<-done
		runner.mu.Lock()
		if m.closed.Load() {
			cancel()
			return nil, errf(503, "服务正在关闭")
		}
		// Another merge may have been started while the lock was released.
		if runner.job != nil && runner.job.state == MergeRunning {
			cancel()
			return nil, errf(409, "已有一个合并在进行，请等它结束")
		}
	}
	runner.job = job

	m.wg.Add(1)
	go m.runMerge(ctx, job, parts, realDir, dirIndexPath, o.Env.Idx, mf, o.DeleteParts, o.DeleteWhileMerging)
	logger.Infof("[relay] merge start id=%s output=%q parts=%d total=%s", id, o.OutputName, len(parts), humanBytes(total))
	return job.status(), nil
}

// MergeStatus returns the job with the given id. Only the user who started it
// may read it: the random id is the only capability the request carries, and
// another user's output name and sizes are none of our business.
func (m *Manager) MergeStatus(id, username string) (*MergeStatus, error) {
	runner := m.merges
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if id == "" || runner.job == nil || runner.job.id != id {
		return nil, errf(404, "合并任务不存在")
	}
	if runner.job.owner != username {
		return nil, errf(403, "这不是你的合并任务")
	}
	return runner.job.status(), nil
}

// randomID returns a short random hex id for a merge job.
func randomID() string {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// parseMergeParts validates the part names and returns them sorted by index
// with their common base name (FR-20 / FR-21).
func parseMergeParts(names []string) ([]mergePart, string, error) {
	if len(names) == 0 {
		return nil, "", errf(400, "没有选中分片")
	}
	parts := make([]mergePart, 0, len(names))
	base := ""
	seen := map[int]string{}
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." || SanitizeFileName(name) != name {
			return nil, "", errf(400, "分片文件名无效：%q", name)
		}
		b, ok := baseNameOfPart(name)
		if !ok {
			return nil, "", errf(400, "%s 不是分片文件（应以 .partNNNN 结尾）", name)
		}
		if base == "" {
			base = b
		} else if b != base {
			return nil, "", errf(400, "选中的分片基础文件名不一致：%s 和 %s", base, b)
		}
		idx := partIndexOfPart(name)
		if idx < 1 {
			// .part0000 would index Hashes[-1] later; the numbering starts at 1.
			return nil, "", errf(400, "%s 不是分片文件（序号应从 .part0001 开始）", name)
		}
		if prev, dup := seen[idx]; dup {
			return nil, "", errf(400, "分片 %s 和 %s 序号重复", prev, name)
		}
		seen[idx] = name
		parts = append(parts, mergePart{name: name, index: idx})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].index < parts[j].index })
	return parts, base, nil
}

func hasPart(parts []mergePart, index int) bool {
	for _, p := range parts {
		if p.index == index {
			return true
		}
	}
	return false
}

// partsSurvival says what happened to the part files when a merge stopped.
// "分片保持原样" is a lie once deleteWhileMerging has been deleting the parts it
// already merged in, and the user would go looking for files that are gone.
func partsSurvival(deleteWhileMerging bool) string {
	if deleteWhileMerging {
		return "已并入的分片已删除，其余保持原样"
	}
	return "分片保持原样"
}

// runMerge concatenates the parts into output.merging while hashing each one
// against the manifest, then renames the result into place (FR-23, FR-25).
func (m *Manager) runMerge(ctx context.Context, job *mergeJob, parts []mergePart, realDir, dirIndexPath string, idx Index, mf *Manifest, deleteParts, deleteWhileMerging bool) {
	defer m.wg.Done()
	defer close(job.done)
	defer m.recoverMergePanic(job, deleteWhileMerging)

	tmpPath := filepath.Join(realDir, job.outputName+mergingSuffix)
	outPath := filepath.Join(realDir, job.outputName)
	// D-07: a leftover .merging from an interrupted merge is always disposable.
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.finishMerge(job, fmt.Sprintf("无法清理上次的临时文件：%v", err))
		return
	}
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		m.finishMerge(job, fmt.Sprintf("无法创建临时文件：%v", err))
		return
	}

	fail := func(msg string) {
		tmp.Close()
		_ = os.Remove(tmpPath)
		m.finishMerge(job, msg)
	}
	var written int64
	buf := make([]byte, 1<<20)
	for _, p := range parts {
		if ctx.Err() != nil {
			fail("合并已取消")
			return
		}
		m.updateMerge(job, func(j *mergeJob) { j.current = p.index })
		// Checked again here: the part may have been swapped for a symlink
		// since Merge() validated the request.
		partPath := filepath.Join(realDir, p.name)
		if info, lerr := os.Lstat(partPath); lerr != nil {
			fail(fmt.Sprintf("无法读取第 %d 片：%v", p.index, lerr))
			return
		} else if !info.Mode().IsRegular() {
			fail(fmt.Sprintf("第 %d 片不是普通文件", p.index))
			return
		}
		f, err := os.Open(partPath)
		if err != nil {
			fail(fmt.Sprintf("无法读取第 %d 片：%v", p.index, err))
			return
		}
		h := sha256.New()
		var n int64
		for {
			rn, rerr := f.Read(buf)
			if rn > 0 {
				if _, werr := tmp.Write(buf[:rn]); werr != nil {
					f.Close()
					fail(diskWriteError(realDir, werr).Error())
					return
				}
				h.Write(buf[:rn])
				n += int64(rn)
				m.updateMerge(job, func(j *mergeJob) { j.processed += int64(rn) })
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				f.Close()
				fail(fmt.Sprintf("读取第 %d 片失败：%v", p.index, rerr))
				return
			}
		}
		f.Close()
		sum := hex.EncodeToString(h.Sum(nil))
		if mf != nil && mf.Hashes[p.index-1] != nil && *mf.Hashes[p.index-1] != sum {
			fail(fmt.Sprintf("第 %d 片 SHA256 不一致，合并已中止；%s", p.index, partsSurvival(deleteWhileMerging)))
			return
		}
		m.updateMerge(job, func(j *mergeJob) { j.verified++ })
		written += n
		if deleteWhileMerging {
			if err := os.Remove(filepath.Join(realDir, p.name)); err != nil {
				logger.Warningf("[relay] merge: remove part %d after verify: %v", p.index, err)
			}
		}
	}
	if ctx.Err() != nil {
		fail("合并已取消")
		return
	}
	// FR-25: total size must match the manifest (or, without one, the parts.
	want := written
	if mf != nil {
		want = mf.Size
	}
	if written != want {
		fail(fmt.Sprintf("合并后大小 %s 与预期 %s 不一致", humanBytes(written), humanBytes(want)))
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		m.finishMerge(job, fmt.Sprintf("写入临时文件失败：%v", err))
		return
	}
	// The existence check in Merge() is long past for a big merge, and rename
	// replaces whatever is at outPath: re-check right before, so a file created
	// meanwhile (upload, sync, another relay part) is not silently clobbered.
	if _, err := os.Lstat(outPath); err == nil {
		fail(fmt.Sprintf("目标文件 %s 在合并期间被创建，不覆盖；请改名后重新合并", job.outputName))
		return
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		m.finishMerge(job, fmt.Sprintf("改名失败：%v", err))
		return
	}
	if deleteParts {
		for _, p := range parts {
			if err := os.Remove(filepath.Join(realDir, p.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				logger.Warningf("[relay] merge: remove part %d: %v", p.index, err)
			}
		}
	}
	m.updateMerge(job, func(j *mergeJob) { j.state = MergeDone })
	if err := idx.RefreshDirectory(dirIndexPath, false); err != nil {
		logger.Warningf("[relay] merge: refresh index for %q: %v", dirIndexPath, err)
	}
	logger.Infof("[relay] merge done id=%s output=%q size=%s", job.id, job.outputName, humanBytes(written))
}

// updateMerge applies fn to job under the runner lock; a no-op once job has
// been superseded by a newer merge.
func (m *Manager) updateMerge(job *mergeJob, fn func(*mergeJob)) {
	m.merges.mu.Lock()
	defer m.merges.mu.Unlock()
	if m.merges.job == job {
		fn(job)
	}
}

func (m *Manager) finishMerge(job *mergeJob, msg string) {
	m.updateMerge(job, func(j *mergeJob) {
		j.state = MergeError
		j.err = &msg
	})
	logger.Warningf("[relay] merge failed id=%s: %s", job.id, msg)
}

// recoverMergePanic turns a panic in the merge goroutine into a job error.
func (m *Manager) recoverMergePanic(job *mergeJob, deleteWhileMerging bool) {
	if r := recover(); r != nil {
		logger.Errorf("[relay] merge panic id=%s: %v\n%s", job.id, r, debug.Stack())
		m.updateMerge(job, func(j *mergeJob) {
			j.state = MergeError
			msg := "合并时发生内部错误；" + partsSurvival(deleteWhileMerging)
			j.err = &msg
		})
	}
}
