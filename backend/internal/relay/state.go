package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gtsteffaniak/filebrowser/backend/pkg/settings"
)

// State is the task state machine (todo.md 7.1).
type State string

const (
	// StateNone is reported by Status when no task exists; it is never persisted.
	StateNone        State = "none"
	StateIdle        State = "idle"
	StateDownloading State = "downloading"
	StateReady       State = "ready"
	StateError       State = "error"
	StateFinished    State = "finished"
)

// Task is the persisted (relay-task.json) and in-memory task state. Field
// semantics follow todo.md 18.3. URL and Headers are secrets: never log them
// and never return them from Status.
type Task struct {
	Version         int               `json:"version"`
	State           State             `json:"state"`
	URL             string            `json:"url"`
	Headers         map[string]string `json:"headers,omitempty"`
	Source          string            `json:"source"`
	Dir             string            `json:"dir"`
	Name            string            `json:"name"`
	OriginalName    string            `json:"originalName"`
	Size            int64             `json:"size"`
	Chunk           int64             `json:"chunk"`
	Total           int               `json:"total"`
	Current         int               `json:"current"`
	Confirmed       []int             `json:"confirmed"`
	Hashes          []*string         `json:"hashes"`
	ETag            *string           `json:"etag"`
	LastModified    *string           `json:"lastModified"`
	ReserveBytes    int64             `json:"reserveBytes"`
	SafetyFactor    float64           `json:"safetyFactor"`
	Retries         int               `json:"retries"`
	ResumeCurrent   int               `json:"resumeCurrent"`
	Error           *string           `json:"error"`
	DownloadedBytes int64             `json:"downloadedBytes"`
	StartedAt       time.Time         `json:"startedAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// PartName returns "name.partNNNN" for a 1-based part index.
func (t *Task) PartName(part int) string { return t.Name + fmt.Sprintf(partSuffixFmt, part) }

// TmpName returns the in-progress file name for a part.
func (t *Task) TmpName(part int) string { return t.PartName(part) + tmpSuffix }

// ManifestName returns the manifest file name.
func (t *Task) ManifestName() string { return t.Name + manifestSuffix }

// PartRange returns the inclusive byte range [start,end] of a 1-based part.
// The last part may be shorter (todo.md section 10).
func (t *Task) PartRange(part int) (start, end int64) {
	start = int64(part-1) * t.Chunk
	end = start + t.Chunk - 1
	if end >= t.Size {
		end = t.Size - 1
	}
	return start, end
}

// PartLen returns the exact byte length of a part.
func (t *Task) PartLen(part int) int64 {
	start, end := t.PartRange(part)
	return end - start + 1
}

// IsConfirmed reports whether part was already confirmed and deleted here.
func (t *Task) IsConfirmed(part int) bool {
	for _, p := range t.Confirmed {
		if p == part {
			return true
		}
	}
	return false
}

// setError records a failure message and flips the state to error.
func (t *Task) setError(msg string) {
	t.State = StateError
	t.Error = &msg
}

// statePath is <database dir>/relay-task.json (FR-30).
func statePath() string {
	return filepath.Join(filepath.Dir(settings.Config.Server.DatabaseV2.Path), StateFileName)
}

// writeJSONAtomic writes v to path via a .tmp file and rename, mode 0600.
func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + tmpSuffix
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadTask reads the state file. A missing file means "no task" (nil, nil).
func loadTask() (*Task, error) {
	data, err := os.ReadFile(statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Task
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("状态文件损坏: %w", err)
	}
	return &t, nil
}

// removeState deletes the state file, ignoring a missing file.
func removeState() error {
	err := os.Remove(statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// recover applies restart recovery (FR-31): a part that was mid-download is
// marked failed-but-retryable; its .tmp is kept so the retry resumes (FR-18).
func (t *Task) recover() {
	if t.State != StateDownloading {
		return
	}
	t.setError("进程重启中断，可重试（将从已下载位置续传）")
}
