// Package relay implements staged ("relay") downloads: a large remote file is
// fetched in parts into a source directory, one part at a time, so disk usage
// on the server never exceeds a single part. Parts are later merged back into
// the original file (usually on a Windows machine) with SHA256 verification.
//
// The HTTP layer lives in internal/web/relay.go; this package holds the state
// machine, upstream fetching, SSRF protection and manifest handling only.
// Design, data formats and decisions D-01..D-07 are specified in todo.md.
package relay

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ManifestVersion is the manifest format version written by this build.
	ManifestVersion = 1
	// TaskVersion is the state file format version written by this build.
	TaskVersion = 1
	// StateFileName is the single-task state file, stored next to the SQLite database.
	StateFileName = "relay-task.json"
	// MinChunk is the lower bound for a part size (todo.md section 8).
	MinChunk int64 = 64 << 20
	// ChunkAlign is the alignment a suggested part size is rounded down to.
	ChunkAlign int64 = 64 << 20
	// MaxFileNameBytes caps a sanitized file name (D-04), in UTF-8 bytes.
	MaxFileNameBytes = 200
	// DefaultReserveMB and DefaultSafetyFactor are the D-03 defaults; the
	// reserve applies when a start request omits reserveMB (todo.md 18.4
	// "不传用默认").
	DefaultReserveMB          = 1024
	DefaultReserveBytes int64 = DefaultReserveMB << 20
	DefaultSafetyFactor       = 0.5
	// MaxMBField bounds the chunkSizeMB and reserveMB request fields so that
	// their << 20 conversion to bytes cannot overflow int64.
	MaxMBField = 1 << 20
	// MaxAutoRetries is the automatic retry budget per part (D-02, FR-13).
	MaxAutoRetries = 3
	// maxTotalParts: part files are named .partNNNN, so at most 9999 parts.
	maxTotalParts = 9999
	// partSuffixFmt formats the .partNNNN suffix (FR-08).
	partSuffixFmt = ".part%04d"
	// tmpSuffix is appended while a part is still downloading (FR-08).
	tmpSuffix = ".tmp"
	// manifestSuffix is appended to the base name (todo.md 4.2).
	manifestSuffix = ".manifest.json"
	// speedWindow is the averaging window for the reported download speed.
	speedWindow = 5 * time.Second
	// progressFlushInterval is how often in-memory progress is persisted.
	progressFlushInterval = time.Second
	// userAgent is sent to upstream servers.
	userAgent = "filebrowser-relay/1"
)

// retryBackoff is the delay before automatic retry n (D-02).
var retryBackoff = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}

// Error carries an HTTP status alongside a user-readable message. Handlers
// surface it verbatim as {"status": n, "message": msg}.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func errf(status int, format string, args ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}

var (
	defaultManager atomic.Pointer[Manager]
	initOnce       sync.Once
	initErr        error
)

// Init creates the process-wide manager, restores any persisted task and
// starts its background workers. It is idempotent and called once from
// app.WireServicesWithContext, after settings and the database are ready.
func Init(ctx context.Context) error {
	initOnce.Do(func() {
		m, err := NewManager(ctx, NewClient())
		if err != nil {
			initErr = err
			return
		}
		defaultManager.Store(m)
	})
	return initErr
}

// NewManager builds a manager on top of the persisted task (if any) and uses
// client for every upstream fetch. Init is the production entry point and
// passes NewClient(); tests inject a plain client so loopback servers work
// despite the SSRF dial policy. The caller owns the returned manager (Close).
func NewManager(ctx context.Context, client *http.Client) (*Manager, error) {
	return newManager(ctx, client)
}

// Default returns the process-wide manager, or nil before Init succeeded.
func Default() *Manager { return defaultManager.Load() }

// SetDefault installs the process-wide manager. Init calls it; tests use it to
// substitute a manager with a test client.
func SetDefault(m *Manager) { defaultManager.Store(m) }
