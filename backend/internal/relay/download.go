package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// retryableError marks a failure that is worth an automatic retry (D-02).
type retryableError struct{ err error }

func (e *retryableError) Error() string { return e.err.Error() }
func (e *retryableError) Unwrap() error { return e.err }

func retryable(err error) error { return &retryableError{err: err} }

func isRetryable(err error) bool {
	var re *retryableError
	return errors.As(err, &re)
}

// blockedAddressError is returned by the SSRF dial check; never retry it.
type blockedAddressError struct{ err error }

func (e *blockedAddressError) Error() string { return e.err.Error() }
func (e *blockedAddressError) Unwrap() error { return e.err }

// readStallTimeout is how long an attempt may go without receiving a single
// byte before it is abandoned as retryable (see downloadPart). A variable so
// tests can shorten it.
var readStallTimeout = 60 * time.Second

// probeResult is what the 1-byte Range request reveals about the upstream file.
type probeResult struct {
	Size         int64
	Name         string // sanitized (D-04)
	OriginalName string // as served by the upstream, for display only
	ETag         *string
	LastModified *string
}

// applyHeaders sets user-supplied upstream headers (FR-15).
func applyHeaders(req *http.Request, headers map[string]string) {
	for k, v := range headers {
		req.Header.Set(k, v)
	}
}

func headerPtr(h http.Header, key string) *string {
	v := h.Get(key)
	if v == "" {
		return nil
	}
	return &v
}

// redactURL strips the query (which may carry signatures) for error messages.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// upstreamStatusError maps an upstream status to a user-readable error,
// marking 408/425/429/5xx retryable (D-02).
func upstreamStatusError(status int) error {
	switch status {
	case http.StatusForbidden, http.StatusUnauthorized:
		return errf(422, "上游拒绝访问（HTTP %d）：链接可能已过期，或需要 Authorization，请更换链接或添加 Header", status)
	case http.StatusNotFound, http.StatusGone:
		return errf(422, "上游文件不存在（HTTP %d）", status)
	case http.StatusRequestedRangeNotSatisfiable:
		return retryable(errf(502, "上游返回 416，本地 .tmp 已失效，将从头重下本片"))
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return retryable(errf(502, "上游返回 HTTP %d", status))
	}
	if status >= 500 {
		return retryable(errf(502, "上游返回 HTTP %d", status))
	}
	return errf(502, "上游返回 HTTP %d", status)
}

// transportError classifies a client.Do failure. Only a cancelled *request*
// context is fatal-as-cancelled: net.Dialer implements its own Timeout with a
// context too, so inspecting the error chain for DeadlineExceeded would misread
// a dial timeout as a cancellation. A blocked address is fatal; everything
// else at the network level is retryable. URLs are redacted so signed query
// strings never reach logs or the UI.
func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errf(499, "请求已取消")
	}
	var blocked *blockedAddressError
	if errors.As(err, &blocked) {
		return errf(400, "%v", blocked)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return retryable(errf(502, "连接上游失败: %v (%s)", ue.Err, redactURL(ue.URL)))
	}
	return retryable(errf(502, "连接上游失败: %v", err))
}

// parseContentRangeTotal parses "bytes start-end/total" and returns total.
func parseContentRangeTotal(v string) (int64, bool) {
	rest, ok := stripContentRangePrefix(v)
	if !ok {
		return 0, false
	}
	slash := strings.LastIndex(rest, "/")
	if slash < 0 {
		return 0, false
	}
	total, err := strconv.ParseInt(rest[slash+1:], 10, 64)
	if err != nil {
		return 0, false
	}
	return total, true
}

func stripContentRangePrefix(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) < 6 || !strings.EqualFold(v[:6], "bytes ") {
		return "", false
	}
	return strings.TrimSpace(v[6:]), true
}

// checkContentRange verifies that a 206 response describes exactly
// [wantStart, wantEnd] of total (todo.md 7.2 step 2).
func checkContentRange(v string, wantStart, wantEnd, total int64) error {
	rest, ok := stripContentRangePrefix(v)
	if !ok {
		return retryable(errf(502, "上游 206 响应缺少 Content-Range"))
	}
	slash := strings.LastIndex(rest, "/")
	dash := strings.Index(rest, "-")
	if slash < 0 || dash < 0 || dash > slash {
		return retryable(errf(502, "上游 Content-Range 格式无效: %q", v))
	}
	gotTotal, err1 := strconv.ParseInt(rest[slash+1:], 10, 64)
	gotStart, err2 := strconv.ParseInt(rest[:dash], 10, 64)
	gotEnd, err3 := strconv.ParseInt(rest[dash+1:slash], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return retryable(errf(502, "上游 Content-Range 格式无效: %q", v))
	}
	if gotTotal != total {
		return errf(422, "上游文件总大小已变化（%s，任务记录 %s），请重新开始任务", humanBytes(gotTotal), humanBytes(total))
	}
	if gotStart != wantStart || gotEnd != wantEnd {
		return retryable(errf(502, "上游返回范围 %d-%d 与请求的 %d-%d 不一致", gotStart, gotEnd, wantStart, wantEnd))
	}
	return nil
}

// checkValidators implements D-01: compare ETag, else Last-Modified, with the
// values recorded for the task, before any body byte is consumed.
func (t *Task) checkValidators(h http.Header) error {
	if t.ETag != nil {
		if got := h.Get("ETag"); got != "" && got != *t.ETag {
			return errf(422, "上游文件已变化（ETag 不同），请重新开始任务")
		}
		return nil
	}
	if t.LastModified != nil {
		if got := h.Get("Last-Modified"); got != "" && got != *t.LastModified {
			return errf(422, "上游文件已变化（Last-Modified 不同），请重新开始任务")
		}
	}
	return nil
}

// probe issues a 1-byte Range request to learn the size, validators and file
// name (FR-03). It never reads more than 1 MiB and creates nothing on disk.
func probe(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, explicitName string) (*probeResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errf(400, "链接格式无效: %v", err)
	}
	err = ValidateURL(ctx, u)
	if err != nil {
		return nil, errf(400, "%v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errf(400, "链接格式无效: %v", err)
	}
	req.Header.Set("User-Agent", userAgent)
	applyHeaders(req, headers)
	// Fixed after the user's headers: a custom Range or Accept-Encoding would
	// fetch the wrong bytes. User-Agent stays overridable on purpose.
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := client.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode == http.StatusOK {
		return nil, errf(422, "上游不支持 Range 请求（返回 200 而不是 206），无法分片下载")
	}
	if resp.StatusCode != http.StatusPartialContent {
		return nil, upstreamStatusError(resp.StatusCode)
	}
	total, ok := parseContentRangeTotal(resp.Header.Get("Content-Range"))
	if !ok || total <= 0 {
		return nil, errf(422, "上游没有在 Content-Range 里给出文件总大小，无法分片下载")
	}
	name, original := pickFileName(explicitName, resp.Header.Get("Content-Disposition"), u, resp.Request.URL)
	return &probeResult{
		Size:         total,
		Name:         name,
		OriginalName: original,
		ETag:         headerPtr(resp.Header, "ETag"),
		LastModified: headerPtr(resp.Header, "Last-Modified"),
	}, nil
}

// resumeOffset returns how many bytes of an existing .tmp can be reused for a
// part of the given length (FR-18). A .tmp longer than the part is stale and
// is removed.
func resumeOffset(tmpPath string, partLen int64) (int64, error) {
	info, err := os.Stat(tmpPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if info.Size() > partLen {
		if err := os.Remove(tmpPath); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return info.Size(), nil
}

// hashFilePrefix feeds the first n bytes of path into h so that a resumed
// download still yields the digest of the whole part.
func hashFilePrefix(h hash.Hash, path string, n int64) error {
	f, err := os.Open(path)
	if err != nil {
		return errf(500, "读取已下载的部分失败: %v", err)
	}
	defer f.Close()
	if _, err := io.CopyN(h, f, n); err != nil {
		return errf(500, "读取已下载的部分失败: %v", err)
	}
	return nil
}

// downloadPart fetches the remaining bytes of part into tmpPath, resuming from
// the file's current length (FR-18), and returns the hex SHA256 of the whole
// part. report is called with each chunk of bytes written.
func downloadPart(ctx context.Context, client *http.Client, t *Task, part int, tmpPath string, report func(delta int64)) (string, error) {
	start, end := t.PartRange(part)
	partLen := end - start + 1

	// A planted symlink at the .tmp name (predictable from the manifest) would
	// be resumed from and appended to through the link; drop it first, the way
	// merge.go does for its .merging file.
	if info, err := os.Lstat(tmpPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(tmpPath); err != nil {
			return "", errf(500, "无法清理分片临时文件: %v", err)
		}
	}

	offset, err := resumeOffset(tmpPath, partLen)
	if err != nil {
		return "", errf(500, "检查 .tmp 失败: %v", err)
	}
	h := sha256.New()
	if offset > 0 {
		err = hashFilePrefix(h, tmpPath, offset)
		if err != nil {
			return "", err
		}
	}
	if offset == partLen {
		// Fully fetched on an earlier attempt; just verify the length.
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	// The attempt gets its own context so the stall timer below can abort it
	// without looking like a user Cancel (runDownload checks the parent ctx).
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
	if err != nil {
		return "", errf(400, "链接格式无效: %v", err)
	}
	req.Header.Set("User-Agent", userAgent)
	applyHeaders(req, t.Headers)
	// Fixed after the user's headers: a custom Range or Accept-Encoding would
	// fetch the wrong bytes. User-Agent stays overridable on purpose.
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start+offset, end))
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := client.Do(req)
	if err != nil {
		return "", transportError(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			// D-02: the .tmp no longer matches the upstream; drop it and restart.
			_ = os.Remove(tmpPath)
		}
		return "", upstreamStatusError(resp.StatusCode)
	}
	err = checkContentRange(resp.Header.Get("Content-Range"), start+offset, end, t.Size)
	if err != nil {
		return "", err
	}
	err = t.checkValidators(resp.Header)
	if err != nil {
		return "", err
	}

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", errf(500, "无法写入分片文件: %v", err)
	}
	defer f.Close()

	// The client has no overall timeout (parts are multi-gigabyte), so give up
	// on an attempt that receives nothing for readStallTimeout: a CDN that
	// sends the headers and then stalls would keep the task in downloading
	// forever otherwise. Cancelling the attempt context makes the blocked Read
	// return; the failure is retryable like any other dropped connection.
	var stalled atomic.Bool
	stall := time.AfterFunc(readStallTimeout, func() {
		stalled.Store(true)
		cancel()
	})
	defer stall.Stop()

	buf := make([]byte, 1<<20)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(readStallTimeout)
			if _, werr := f.Write(buf[:n]); werr != nil {
				return "", diskWriteError(filepath.Dir(tmpPath), werr)
			}
			h.Write(buf[:n])
			written += int64(n)
			if written > partLen-offset {
				return "", retryable(errf(502, "上游返回的数据超过了请求的范围"))
			}
			if report != nil {
				report(int64(n))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if stalled.Load() {
				return "", retryable(errf(502, "上游 %s 内没有发送任何数据，本片将重试", readStallTimeout))
			}
			return "", retryable(errf(502, "读取上游数据中断: %v", rerr))
		}
	}
	if written != partLen-offset {
		return "", retryable(errf(502, "连接提前结束：本片已下载 %s / %s", humanBytes(offset+written), humanBytes(partLen)))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// diskWriteError reports a write failure; D-02 says never retry these. A full
// disk is the common cause, so the remaining space is included when known.
func diskWriteError(dir string, err error) error {
	msg := fmt.Sprintf("写入分片失败: %v", err)
	if free, ferr := freeSpace(dir); ferr == nil {
		msg += fmt.Sprintf("（磁盘剩余 %s）", humanBytes(int64(free)))
	}
	return errf(500, "%s", msg)
}

// speedMeter computes a rolling bytes-per-second rate over a window from
// cumulative byte samples.
type speedMeter struct {
	mu      sync.Mutex
	window  time.Duration
	samples []speedSample
}

type speedSample struct {
	at    time.Time
	total int64
}

func newSpeedMeter(window time.Duration) *speedMeter {
	return &speedMeter{window: window}
}

func (s *speedMeter) sample(total int64) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.samples = append(s.samples, speedSample{at: now, total: total})
	cutoff := now.Add(-s.window - time.Second)
	for len(s.samples) > 0 && s.samples[0].at.Before(cutoff) {
		s.samples = s.samples[1:]
	}
}

func (s *speedMeter) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.samples = nil
}

// bps returns the rate over the window, or 0 when there is no recent data.
func (s *speedMeter) bps() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.samples) < 2 {
		return 0
	}
	last := s.samples[len(s.samples)-1]
	if time.Since(last.at) > s.window {
		return 0
	}
	// oldest is the earliest sample that still lies inside the window.
	var oldest speedSample
	for _, sm := range s.samples {
		oldest = sm
		if last.at.Sub(sm.at) <= s.window {
			break
		}
	}
	dt := last.at.Sub(oldest.at).Seconds()
	if dt <= 0 {
		return 0
	}
	return int64(float64(last.total-oldest.total) / dt)
}
