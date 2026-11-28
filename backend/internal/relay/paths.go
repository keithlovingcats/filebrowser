package relay

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gtsteffaniak/filebrowser/backend/internal/adapters/fs/fileutils"
	"github.com/gtsteffaniak/filebrowser/backend/internal/utils"
)

// Index is the subset of *indexing.Index the relay module needs. It exists so
// the state machine can be tested without a real index.
type Index interface {
	GetRealPathForMutation(boundIndexPath, indexPath string) (string, error)
	RefreshDirectory(indexPath string, recursive bool) error
}

// Env is the filesystem context of a task, resolved once per request from the
// caller's source and scope so that a scope change takes effect immediately.
type Env struct {
	Idx          Index
	UserScope    string
	RealDir      string // absolute, symlink-resolved directory holding the parts
	DirIndexPath string // scope-joined index path of Task.Dir, for index refreshes
}

// ResolveDir maps a user-supplied directory onto its real path using the same
// chain ResourcePostHandler uses (todo.md section 11, item 3): SanitizePath
// rejects traversal, JoinScopedIndexPath anchors it under the user's scope, and
// GetRealPathForMutation resolves symlinks and enforces containment. The
// directory does not have to exist yet.
func ResolveDir(idx Index, userScope, dir string) (realDir, dirIndexPath string, err error) {
	if idx == nil {
		return "", "", errf(404, "source 不存在")
	}
	if dir == "" {
		dir = "/"
	}
	clean, err := utils.SanitizePath(dir)
	if err != nil {
		return "", "", errf(400, "目录无效: %v", err)
	}
	scope := strings.TrimRight(userScope, "/")
	dirIndexPath = utils.JoinScopedIndexPath(scope, clean)
	realDir, err = idx.GetRealPathForMutation(scope, dirIndexPath)
	if err != nil {
		return "", "", errf(403, "目录不在允许的范围内: %v", err)
	}
	return realDir, dirIndexPath, nil
}

// freeSpace returns the free bytes of the file system that will hold dir. When
// dir does not exist yet it probes the nearest existing ancestor. It is a
// variable so tests can simulate a full disk.
var freeSpace = freeSpaceOf

func freeSpaceOf(dir string) (uint64, error) {
	probe := dir
	for {
		if _, err := os.Stat(probe); err == nil {
			return fileutils.GetFreeSpace(probe)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return 0, fmt.Errorf("目录 %s 及其上级都不存在", dir)
		}
		probe = parent
	}
}

// suggestChunk computes the default part size (todo.md section 8): usable
// space times the safety factor, rounded down to the 64 MB alignment, then
// clamped to [MinChunk, size]. It returns 0 when nothing is usable.
func suggestChunk(free, reserve int64, factor float64, size int64) int64 {
	usable := free - reserve
	if usable <= 0 {
		return 0
	}
	if factor <= 0 || factor > 1 {
		factor = DefaultSafetyFactor
	}
	chunk := int64(float64(usable) * factor)
	chunk -= chunk % ChunkAlign
	if chunk < MinChunk {
		chunk = MinChunk
	}
	if chunk > size {
		chunk = size
	}
	return chunk
}

// totalParts returns ceil(size / chunk) for positive inputs, computed without
// the size+chunk-1 addition so a huge upstream size cannot overflow into a
// negative count; anything above maxTotalParts is reported as maxTotalParts+1.
func totalParts(size, chunk int64) int {
	if chunk <= 0 {
		return maxTotalParts + 1
	}
	q := size / chunk
	if size%chunk != 0 {
		q++
	}
	if q > int64(maxTotalParts) {
		return maxTotalParts + 1
	}
	return int(q)
}

// humanBytes renders n with binary units for user-facing messages.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
