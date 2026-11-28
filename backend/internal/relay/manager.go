package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gtsteffaniak/go-logger/logger"
)

// minManualChunkMB is the smallest part size a user may type; the automatic
// suggestion has the higher MinChunk floor (todo.md section 8).
const minManualChunkMB = 1

// Manager owns the single relay task and its download goroutine. All task
// mutations happen under mu; the goroutine reports progress through atomics so
// Status never blocks on a running download.
type Manager struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	client *http.Client

	mu        sync.Mutex
	task      *Task
	env       Env
	runCancel context.CancelFunc // cancels the current download; nil when none
	runDone   chan struct{}      // closed when the current download goroutine exits

	progress atomic.Int64 // bytes of the current part on disk, including resumed prefix
	speed    *speedMeter
	closed   atomic.Bool
	merges   *mergeRunner
}

func newManager(ctx context.Context, client *http.Client) (*Manager, error) {
	if client == nil {
		client = NewClient()
	}
	m := &Manager{client: client, speed: newSpeedMeter(speedWindow), merges: &mergeRunner{}}
	m.ctx, m.cancel = context.WithCancel(ctx)

	t, err := loadTask()
	if err != nil {
		// A broken state file must not keep the whole server from starting:
		// park it next to itself and carry on without a task.
		logger.Errorf("[relay] %v; moving the state file aside and starting without a task", err)
		if renameErr := os.Rename(statePath(), statePath()+".bad"); renameErr != nil && !errors.Is(renameErr, os.ErrNotExist) {
			logger.Warningf("[relay] could not move the broken state file: %v", renameErr)
		}
		t = nil
	}
	if t != nil {
		t.recover()
		if err := writeJSONAtomic(statePath(), t); err != nil {
			// Not fatal: the recovered task is in memory and every later
			// change persists it again.
			logger.Warningf("[relay] 写入状态文件失败（下次变更时重试）: %v", err)
		}
		m.task = t
		logger.Infof("[relay] restored task %q state=%s part=%d/%d", t.Name, t.State, t.Current, t.Total)
	}

	m.wg.Add(1)
	go m.progressLoop()
	return m, nil
}

// Close cancels any running download and waits for background goroutines.
func (m *Manager) Close(ctx context.Context) error {
	m.closed.Store(true)
	m.cancel()
	// Stop a running merge too; a multi-GB merge must not hold shutdown hostage.
	if runner := m.merges; runner != nil {
		runner.mu.Lock()
		if runner.job != nil && runner.job.cancel != nil && runner.job.state == MergeRunning {
			runner.job.cancel()
		}
		runner.mu.Unlock()
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// progressLoop samples the speed and persists in-memory progress once a second.
func (m *Manager) progressLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(progressFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			total := m.progress.Load()
			m.speed.sample(total)
			m.mu.Lock()
			if m.task != nil && m.task.State == StateDownloading {
				m.task.DownloadedBytes = total
				if err := writeJSONAtomic(statePath(), m.task); err != nil {
					logger.Warningf("[relay] persist progress: %v", err)
				}
			}
			m.mu.Unlock()
		}
	}
}

// statusHost returns the host part of a URL for display, never the query.
func statusHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// persistLocked writes the task to the state file; the caller holds m.mu.
func (m *Manager) persistLocked() {
	if m.task == nil {
		return
	}
	m.task.UpdatedAt = time.Now().UTC()
	if err := writeJSONAtomic(statePath(), m.task); err != nil {
		logger.Warningf("[relay] write state: %v", err)
	}
}

// setRetries records the automatic retry count from the download goroutine.
func (m *Manager) setRetries(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task != nil && m.task.State == StateDownloading {
		m.task.Retries = n
		m.persistLocked()
	}
}

// Status is the redacted task view returned to the UI (todo.md 18.4). It
// never contains the URL or custom headers.
type Status struct {
	State           State      `json:"state"`
	Current         int        `json:"current"`
	Total           int        `json:"total"`
	Chunk           int64      `json:"chunk"`
	Size            int64      `json:"size"`
	Name            string     `json:"name"`
	OriginalName    string     `json:"originalName"`
	Dir             string     `json:"dir"`
	Source          string     `json:"source"`
	URLHost         string     `json:"urlHost"`
	Confirmed       []int      `json:"confirmed"`
	Hashes          []*string  `json:"hashes"`
	CurrentPart     *PartInfo  `json:"currentPart"`
	DownloadedBytes int64      `json:"downloadedBytes"`
	SpeedBps        int64      `json:"speedBps"`
	Retries         int        `json:"retries"`
	Error           *string    `json:"error"`
	FreeBytes       uint64     `json:"freeBytes"`
	ResumeCurrent   int        `json:"resumeCurrent"`
	Validators      Validators `json:"validators"`
}

// Validators tells the UI which upstream change detector is in effect (D-01).
type Validators struct {
	HasETag         bool `json:"hasEtag"`
	HasLastModified bool `json:"hasLastModified"`
}

// PartInfo describes the part the user needs to fetch or that is being fetched.
type PartInfo struct {
	Index    int     `json:"index"`
	FileName string  `json:"fileName"`
	Size     int64   `json:"size"`
	SHA256   *string `json:"sha256"`
}

// Status returns the current task view, or a StateNone view without a task.
func (m *Manager) Status() *Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Status{State: StateNone, Confirmed: []int{}, Hashes: []*string{}}
	t := m.task
	if t == nil {
		return s
	}
	s.State = t.State
	s.Current = t.Current
	s.Total = t.Total
	s.Chunk = t.Chunk
	s.Size = t.Size
	s.Name = t.Name
	s.OriginalName = t.OriginalName
	s.Dir = t.Dir
	s.Source = t.Source
	s.URLHost = statusHost(t.URL)
	s.Confirmed = append([]int{}, t.Confirmed...)
	s.Hashes = append([]*string{}, t.Hashes...)
	s.Retries = t.Retries
	s.Error = t.Error
	s.ResumeCurrent = t.ResumeCurrent
	s.Validators = Validators{HasETag: t.ETag != nil, HasLastModified: t.LastModified != nil}
	if t.State == StateDownloading {
		s.DownloadedBytes = m.progress.Load()
		s.SpeedBps = m.speed.bps()
	} else {
		s.DownloadedBytes = t.DownloadedBytes
	}
	if t.Current >= 1 && t.Current <= t.Total {
		pi := &PartInfo{Index: t.Current, FileName: t.PartName(t.Current), Size: t.PartLen(t.Current)}
		if t.State == StateReady {
			pi.SHA256 = t.Hashes[t.Current-1]
		}
		s.CurrentPart = pi
	}
	if m.env.RealDir != "" {
		if free, err := freeSpace(m.env.RealDir); err == nil {
			s.FreeBytes = free
		}
	}
	return s
}

// StartOptions is the input of Start (todo.md 18.4 POST /api/relay/start).
type StartOptions struct {
	URL          string
	Headers      map[string]string
	Source       string
	Dir          string
	Name         string
	ChunkSizeMB  int
	ReserveMB    int
	SafetyFactor float64
	DryRun       bool
	Env          Env
}

// StartResult is the response of Start.
type StartResult struct {
	State     State  `json:"state"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Chunk     int64  `json:"chunk"`
	Total     int    `json:"total"`
	Dir       string `json:"dir"`
	FreeBytes uint64 `json:"freeBytes"`
}

// hasUnfinishedTask reports whether the single task slot is occupied.
func (m *Manager) hasUnfinishedTask() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.task != nil && m.task.State != StateFinished
}

// Start probes the upstream and creates the task (FR-02..FR-05, D-03, D-05).
// With DryRun it only reports what would happen and writes nothing.
func (m *Manager) Start(ctx context.Context, o StartOptions) (*StartResult, error) {
	if m.closed.Load() {
		return nil, errf(503, "服务正在关闭")
	}
	if m.hasUnfinishedTask() {
		return nil, errf(409, "已有未完成的任务，同一时刻只允许一个任务")
	}
	// Bounded: the << 20 shift below must not overflow int64 (a huge value
	// used to reach totalParts/make as 0 or a negative number and panic).
	if o.ChunkSizeMB < 0 || o.ChunkSizeMB > MaxMBField || (o.ChunkSizeMB > 0 && o.ChunkSizeMB < minManualChunkMB) {
		return nil, errf(400, "分片大小必须在 %d 到 %d MB 之间", minManualChunkMB, MaxMBField)
	}
	if o.ReserveMB < 0 || o.ReserveMB > MaxMBField {
		return nil, errf(400, "预留空间必须在 0 到 %d MB 之间", MaxMBField)
	}
	if o.SafetyFactor < 0 || o.SafetyFactor > 1 {
		return nil, errf(400, "安全系数必须在 0 到 1 之间")
	}

	// The probe is a network round trip (up to ~90 s on a slow upstream) and
	// touches nothing on m: keep it out of m.mu so Status() polls, Cancel and
	// the download goroutine keep working while it runs. Everything the probe
	// result is combined with is re-checked under the lock below.
	p, err := probe(ctx, m.client, o.URL, o.Headers, o.Name)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return nil, errf(503, "服务正在关闭")
	}
	if m.task != nil && m.task.State != StateFinished {
		return nil, errf(409, "已有未完成的任务，同一时刻只允许一个任务")
	}

	realDir, dirIndexPath, err := ResolveDir(o.Env.Idx, o.Env.UserScope, o.Dir)
	if err != nil {
		return nil, err
	}
	if !o.DryRun {
		if mkErr := os.MkdirAll(realDir, 0o755); mkErr != nil {
			return nil, errf(500, "创建目录失败: %v", mkErr)
		}
	}
	free, err := freeSpace(realDir)
	if err != nil {
		return nil, errf(500, "%v", err)
	}

	reserve := int64(o.ReserveMB) << 20
	var chunk int64
	if o.ChunkSizeMB > 0 {
		chunk = int64(o.ChunkSizeMB) << 20
		if usable := int64(free) - reserve; chunk > usable {
			// FR-05: refuse and tell the user the maximum.
			return nil, errf(400, "分片大小 %s 超过可用空间 %s（剩余 %s 减预留 %s）",
				humanBytes(chunk), humanBytes(usable), humanBytes(int64(free)), humanBytes(reserve))
		}
		if chunk > p.Size {
			chunk = p.Size
		}
	} else {
		chunk = suggestChunk(int64(free), reserve, o.SafetyFactor, p.Size)
		if chunk <= 0 {
			return nil, errf(400, "没有可用空间：剩余 %s，预留 %s", humanBytes(int64(free)), humanBytes(reserve))
		}
	}
	total := totalParts(p.Size, chunk)
	if total > maxTotalParts {
		return nil, errf(400, "按 %s 分片会切成 %d 片，超过上限 %d 片，请增大分片大小",
			humanBytes(chunk), total, maxTotalParts)
	}

	now := time.Now().UTC()
	t := &Task{
		Version:      TaskVersion,
		State:        StateIdle,
		URL:          o.URL,
		Headers:      o.Headers,
		Source:       o.Source,
		Dir:          path.Join("/", o.Dir),
		Name:         p.Name,
		OriginalName: p.OriginalName,
		Size:         p.Size,
		Chunk:        chunk,
		Total:        total,
		Current:      1,
		Confirmed:    []int{},
		Hashes:       make([]*string, total),
		ETag:         p.ETag,
		LastModified: p.LastModified,
		ReserveBytes: reserve,
		SafetyFactor: o.SafetyFactor,
		StartedAt:    now,
		UpdatedAt:    now,
	}
	if t.SafetyFactor == 0 {
		t.SafetyFactor = DefaultSafetyFactor
	}

	// D-05: a manifest with this name already in the directory means a clash.
	if _, err := os.Stat(filepath.Join(realDir, t.ManifestName())); err == nil {
		return nil, errf(409, "目录里已有 %s，请换目录或改文件名", t.ManifestName())
	}

	res := &StartResult{State: StateIdle, Name: t.Name, Size: t.Size, Chunk: t.Chunk, Total: t.Total, Dir: t.Dir, FreeBytes: free}
	if o.DryRun {
		res.State = "preview"
		return res, nil
	}
	if err := t.writeManifest(realDir); err != nil {
		return nil, errf(500, "写入 manifest 失败: %v", err)
	}
	if err := writeJSONAtomic(statePath(), t); err != nil {
		// The manifest's presence is the D-05 name-clash signal: left behind,
		// it would refuse every retry of the same name with 409 although no
		// task exists.
		if rmErr := removeManifest(realDir, t.Name); rmErr != nil {
			logger.Warningf("[relay] remove manifest after a failed start: %v", rmErr)
		}
		return nil, errf(500, "写入状态文件失败: %v", err)
	}
	m.task = t
	m.env = Env{Idx: o.Env.Idx, UserScope: o.Env.UserScope, RealDir: realDir, DirIndexPath: dirIndexPath}
	m.progress.Store(0)
	m.speed.reset()
	logger.Infof("[relay] start name=%q size=%d chunk=%d total=%d dir=%q host=%s",
		t.Name, t.Size, t.Chunk, t.Total, t.Dir, statusHost(t.URL))
	return res, nil
}

// Next starts downloading the current part (FR-06). It returns the part index.
func (m *Manager) Next(env Env) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.task
	if t == nil {
		return 0, errf(409, "没有任务")
	}
	if t.State != StateIdle {
		return 0, errf(409, "当前状态 %s 不能开始下载", t.State)
	}
	if t.Current > t.Total {
		return 0, errf(409, "所有分片都已完成")
	}
	if err := m.beginPartLocked(t, env, t.Current, 0); err != nil {
		return 0, err
	}
	return t.Current, nil
}

// beginPartLocked re-checks disk space (D-06), flips the task to downloading
// and spawns the download goroutine. The caller holds m.mu.
func (m *Manager) beginPartLocked(t *Task, env Env, part, resumeCurrent int) error {
	if m.closed.Load() {
		return errf(503, "服务正在关闭")
	}
	realDir, dirIndexPath, err := ResolveDir(env.Idx, env.UserScope, t.Dir)
	if err != nil {
		return err
	}
	if mkErr := os.MkdirAll(realDir, 0o755); mkErr != nil {
		return errf(500, "创建目录失败: %v", mkErr)
	}
	partLen := t.PartLen(part)
	tmpPath := filepath.Join(realDir, t.TmpName(part))
	var already int64
	if info, serr := os.Stat(tmpPath); serr == nil && info.Size() <= partLen {
		already = info.Size()
	}
	free, err := freeSpace(realDir)
	if err != nil {
		return errf(500, "%v", err)
	}
	if need := partLen - already; int64(free) < need+t.ReserveBytes {
		return errf(400, "磁盘剩余空间不足：剩余 %s，本片还需 %s，预留 %s",
			humanBytes(int64(free)), humanBytes(need), humanBytes(t.ReserveBytes))
	}

	// Everything below mutates the live task; restore it if the state cannot
	// be persisted, because a "downloading" task without a goroutine answers
	// 409 to every operation until Cancel or a restart.
	prev := *t
	t.State = StateDownloading
	t.Error = nil
	t.Retries = 0
	t.Current = part
	t.ResumeCurrent = resumeCurrent
	t.DownloadedBytes = already
	if err := writeJSONAtomic(statePath(), t); err != nil {
		*t = prev
		return errf(500, "写入状态文件失败: %v", err)
	}

	m.env = Env{Idx: env.Idx, UserScope: env.UserScope, RealDir: realDir, DirIndexPath: dirIndexPath}
	m.progress.Store(already)
	m.speed.reset()
	m.speed.sample(already)

	dlCtx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	m.runCancel = cancel
	m.runDone = done
	m.wg.Add(1)
	go m.runDownload(dlCtx, done, *t, m.env, part)
	return nil
}

// runDownload is the per-part worker: download with resume, retry per D-02,
// then atomically rename, refresh the index (FR-33) and flip to ready. It
// works on a snapshot of the task; only the final state change touches m.task.
func (m *Manager) runDownload(ctx context.Context, done chan struct{}, snapshot Task, env Env, part int) {
	defer m.wg.Done()
	defer close(done)
	// A panic inside one download must never take the whole filebrowser process
	// down; surface it as a task error instead.
	defer m.recoverToTaskError(part)
	t := &snapshot
	tmpPath := filepath.Join(env.RealDir, t.TmpName(part))
	finalPath := filepath.Join(env.RealDir, t.PartName(part))
	report := func(delta int64) { m.progress.Add(delta) }

	var (
		sum     string
		lastErr error
	)
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			m.syncProgressWithTmp(tmpPath, t.PartLen(part))
		}
		sum, lastErr = downloadPart(ctx, m.client, t, part, tmpPath, report)
		if lastErr == nil || ctx.Err() != nil {
			break
		}
		if !isRetryable(lastErr) || attempt >= MaxAutoRetries {
			break
		}
		logger.Warningf("[relay] part %d attempt %d failed, retrying: %v", part, attempt+1, lastErr)
		m.setRetries(attempt + 1)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryBackoff[attempt]):
		}
	}
	if ctx.Err() != nil {
		// Cancelled by Cancel or shutdown; the caller owns the state.
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.runCancel, m.runDone = nil, nil
	if m.task == nil {
		return
	}
	task := m.task
	if lastErr != nil {
		logger.Warningf("[relay] part %d failed: %v", part, lastErr)
		task.setError(lastErr.Error())
		task.DownloadedBytes = m.progress.Load()
		m.persistLocked()
		return
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		task.setError(fmt.Sprintf("分片改名失败: %v", err))
		m.persistLocked()
		return
	}
	// A re-downloaded confirmed part must match the manifest hash (FR-17).
	if prior := task.Hashes[part-1]; prior != nil && *prior != sum {
		_ = os.Remove(finalPath)
		task.setError(fmt.Sprintf("重下的第 %d 片 SHA256 与清单不一致，上游文件可能已变化", part))
		m.persistLocked()
		return
	}
	task.Hashes[part-1] = &sum
	task.State = StateReady
	task.DownloadedBytes = task.PartLen(part)
	if err := task.writeManifest(env.RealDir); err != nil {
		logger.Warningf("[relay] write manifest: %v", err)
	}
	// FR-33: make the part visible in the file list without waiting for a rescan.
	if err := env.Idx.RefreshDirectory(env.DirIndexPath, false); err != nil {
		logger.Warningf("[relay] refresh index for %q: %v", env.DirIndexPath, err)
	}
	m.persistLocked()
	logger.Infof("[relay] part %d/%d ready (%s)", part, task.Total, humanBytes(task.PartLen(part)))
}

// syncProgressWithTmp re-reads how much of the part is on disk before a retry:
// an attempt that restarts from byte 0 (.tmp removed after a 416, or longer
// than the part) must not keep counting the bytes that were just discarded.
func (m *Manager) syncProgressWithTmp(tmpPath string, partLen int64) {
	info, err := os.Stat(tmpPath)
	if err != nil || info.Size() == 0 || info.Size() > partLen {
		m.progress.Store(0)
	}
}

// recoverToTaskError converts a panic in the download goroutine into a task
// error so the process survives and the user can retry or cancel. It is used
// as a deferred call; the caller must not hold m.mu.
func (m *Manager) recoverToTaskError(part int) {
	r := recover()
	if r == nil {
		return
	}
	logger.Errorf("[relay] internal error while downloading part %d: %v\n%s", part, r, debug.Stack())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runCancel, m.runDone = nil, nil
	if m.task != nil && m.task.State == StateDownloading {
		m.task.setError(fmt.Sprintf("下载第 %d 片时发生内部错误，可重试或取消", part))
		m.task.DownloadedBytes = m.progress.Load()
		m.persistLocked()
	}
}

// ConfirmResult is the response of Confirm.
type ConfirmResult struct {
	State   State `json:"state"`
	Current int   `json:"current"`
}

// Confirm deletes the ready part (FR-11) and optionally starts the next one.
func (m *Manager) Confirm(startNext bool, env Env) (*ConfirmResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.task
	if t == nil {
		return nil, errf(409, "没有任务")
	}
	if t.State != StateReady {
		return nil, errf(409, "当前状态 %s 不能确认", t.State)
	}
	realDir, dirIndexPath, err := ResolveDir(env.Idx, env.UserScope, t.Dir)
	if err != nil {
		return nil, err
	}
	part := t.Current
	if err := os.Remove(filepath.Join(realDir, t.PartName(part))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errf(500, "删除分片失败: %v", err)
	}
	if err := env.Idx.RefreshDirectory(dirIndexPath, false); err != nil {
		logger.Warningf("[relay] refresh index for %q: %v", dirIndexPath, err)
	}
	t.UpdatedAt = time.Now().UTC()

	// FR-17 re-download mode: the part was only fetched for verification.
	if resume := t.ResumeCurrent; resume != 0 {
		t.ResumeCurrent = 0
		t.Current = resume
		t.State = StateIdle
		m.persistLocked()
		return &ConfirmResult{State: StateIdle, Current: t.Current}, nil
	}

	t.Confirmed = append(t.Confirmed, part)
	sort.Ints(t.Confirmed)
	if part == t.Total {
		t.State = StateFinished
		if err := t.writeManifest(realDir); err != nil {
			logger.Warningf("[relay] write manifest: %v", err)
		}
		m.persistLocked()
		return &ConfirmResult{State: StateFinished, Current: part}, nil
	}
	t.Current = part + 1
	if err := t.writeManifest(realDir); err != nil {
		logger.Warningf("[relay] write manifest: %v", err)
	}
	if startNext {
		if err := m.beginPartLocked(t, env, t.Current, 0); err != nil {
			t.State = StateIdle
			m.persistLocked()
			return nil, err
		}
		return &ConfirmResult{State: StateDownloading, Current: t.Current}, nil
	}
	t.State = StateIdle
	m.persistLocked()
	return &ConfirmResult{State: StateIdle, Current: t.Current}, nil
}

// Retry re-downloads the failed current part (part == 0) or a confirmed part
// (FR-13, FR-17). It returns the part index being downloaded.
func (m *Manager) Retry(part int, env Env) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.task
	if t == nil {
		return 0, errf(409, "没有任务")
	}
	if part == 0 {
		if t.State != StateError {
			return 0, errf(409, "当前状态 %s 不能重试", t.State)
		}
		if err := m.beginPartLocked(t, env, t.Current, t.ResumeCurrent); err != nil {
			return 0, err
		}
		return t.Current, nil
	}
	if t.State != StateIdle {
		return 0, errf(409, "重下已确认分片只在 idle 状态允许，当前是 %s", t.State)
	}
	if part < 1 || part > t.Total {
		return 0, errf(404, "分片序号 %d 超出范围 1 到 %d", part, t.Total)
	}
	if !t.IsConfirmed(part) {
		return 0, errf(400, "第 %d 片没有被确认过，只能重下已确认的分片", part)
	}
	if err := m.beginPartLocked(t, env, part, t.Current); err != nil {
		return 0, err
	}
	return part, nil
}

// ChangeURL swaps the upstream URL for signed links that expired (FR-16). The
// new link must serve a file of exactly the same size whose validator (ETag,
// else Last-Modified) did not change when both sides have one; validators are
// re-recorded per D-01.
func (m *Manager) ChangeURL(ctx context.Context, rawURL string, headers map[string]string, replaceHeaders bool, env Env) error {
	m.mu.Lock()
	t := m.task
	if t == nil {
		m.mu.Unlock()
		return errf(409, "没有任务")
	}
	if t.State == StateDownloading || t.State == StateFinished {
		m.mu.Unlock()
		return errf(409, "当前状态 %s 不能更换链接", t.State)
	}
	merged := t.Headers
	if replaceHeaders {
		merged = headers
	}
	// The probe is a network round trip: run it without m.mu (the UI polls
	// status every second in the error state this is used from) and re-validate
	// the task under the lock afterwards.
	name := t.Name
	m.mu.Unlock()
	p, err := probe(ctx, m.client, rawURL, merged, name)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task != t {
		return errf(409, "任务已变化，请重试")
	}
	if t.State == StateDownloading || t.State == StateFinished {
		return errf(409, "当前状态 %s 不能更换链接", t.State)
	}
	if p.Size != t.Size {
		return errf(422, "新链接的文件大小 %s 与任务记录的 %s 不一致", humanBytes(p.Size), humanBytes(t.Size))
	}
	// A link swap is for an expired signature on the same file. When both
	// probes carry the same validator and it differs, the file changed: the
	// kept .tmp and the already confirmed parts belong to the old one, so
	// continuing would pass the manifest check on a mix of two files.
	if err := fileChanged(t, p); err != nil {
		return err
	}
	t.URL = rawURL
	if replaceHeaders {
		t.Headers = headers
	}
	t.ETag = p.ETag
	t.LastModified = p.LastModified
	if realDir, _, err := ResolveDir(env.Idx, env.UserScope, t.Dir); err == nil {
		if err := t.writeManifest(realDir); err != nil {
			logger.Warningf("[relay] write manifest: %v", err)
		}
	}
	m.persistLocked()
	logger.Infof("[relay] url changed host=%s", statusHost(rawURL))
	return nil
}

// fileChanged reports whether the new link serves a different file than the
// one the task recorded (D-01 comparison): ETag when both sides have one,
// otherwise Last-Modified. Without a comparable validator only the size check
// applies.
func fileChanged(t *Task, p *probeResult) error {
	if t.ETag != nil && p.ETag != nil {
		if *t.ETag != *p.ETag {
			return errf(422, "新链接的文件已变化（ETag 不同），请重新开始任务")
		}
		return nil
	}
	if t.ETag == nil && t.LastModified != nil && p.LastModified != nil && *t.LastModified != *p.LastModified {
		return errf(422, "新链接的文件已变化（Last-Modified 不同），请重新开始任务")
	}
	return nil
}

// Cancel stops any download and removes the .tmp, unconfirmed parts, manifest
// and state file (FR-14). A finished task only has its state removed.
func (m *Manager) Cancel(env Env) error {
	m.mu.Lock()
	t := m.task
	cancel, done := m.runCancel, m.runDone
	m.mu.Unlock()

	if t == nil {
		return errf(409, "没有任务")
	}
	if cancel != nil {
		cancel()
		<-done
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	t = m.task
	if t == nil {
		return nil
	}
	if t.State != StateFinished {
		// Cleaning up files is best effort: when the source or the directory
		// can no longer be resolved the task must still be cancellable,
		// otherwise the single task slot stays occupied and Start answers 409
		// forever.
		realDir, dirIndexPath, err := ResolveDir(env.Idx, env.UserScope, t.Dir)
		switch {
		case err != nil:
			logger.Warningf("[relay] cancel: cannot clean up files in %q: %v", t.Dir, err)
		default:
			_ = os.Remove(filepath.Join(realDir, t.TmpName(t.Current)))
			for i := 1; i <= t.Total; i++ {
				if !t.IsConfirmed(i) {
					_ = os.Remove(filepath.Join(realDir, t.PartName(i)))
				}
			}
			if err := removeManifest(realDir, t.Name); err != nil {
				logger.Warningf("[relay] remove manifest: %v", err)
			}
			if err := env.Idx.RefreshDirectory(dirIndexPath, false); err != nil {
				logger.Warningf("[relay] refresh index for %q: %v", dirIndexPath, err)
			}
		}
	}
	if err := removeState(); err != nil {
		return errf(500, "删除状态文件失败: %v", err)
	}
	m.task = nil
	m.env = Env{}
	m.progress.Store(0)
	m.speed.reset()
	logger.Infof("[relay] cancelled name=%q", t.Name)
	return nil
}
