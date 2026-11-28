package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

// Manifest is the per-file manifest written next to the parts (todo.md 18.2).
// It never contains the URL, headers or tokens.
type Manifest struct {
	Version      int       `json:"version"`
	Name         string    `json:"name"`
	OriginalName string    `json:"originalName"`
	Size         int64     `json:"size"`
	Chunk        int64     `json:"chunk"`
	Total        int       `json:"total"`
	Hashes       []*string `json:"hashes"`
	ETag         *string   `json:"etag"`
	LastModified *string   `json:"lastModified"`
	CreatedAt    time.Time `json:"createdAt"`
}

// Manifest builds the manifest view of the task.
func (t *Task) Manifest() *Manifest {
	return &Manifest{
		Version:      ManifestVersion,
		Name:         t.Name,
		OriginalName: t.OriginalName,
		Size:         t.Size,
		Chunk:        t.Chunk,
		Total:        t.Total,
		Hashes:       t.Hashes,
		ETag:         t.ETag,
		LastModified: t.LastModified,
		CreatedAt:    t.StartedAt,
	}
}

// writeManifest persists the manifest atomically into dir.
func (t *Task) writeManifest(dir string) error {
	return writeJSONAtomic(filepath.Join(dir, t.ManifestName()), t.Manifest())
}

// loadManifest reads and validates the manifest for base name in dir.
// It returns (nil, nil) when the file does not exist.
func loadManifest(dir, name string) (*Manifest, error) {
	path := filepath.Join(dir, name+manifestSuffix)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest 不是合法 JSON: %w", err)
	}
	if err := validateManifest(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// validateManifest enforces the consistency rules in todo.md 18.2.
func validateManifest(m *Manifest) error {
	if m.Version != ManifestVersion {
		return fmt.Errorf("manifest 版本不支持: %d", m.Version)
	}
	if m.Size <= 0 || m.Chunk <= 0 || m.Total <= 0 {
		return errors.New("manifest 字段无效")
	}
	if m.Total > 1 && m.Chunk > math.MaxInt64/int64(m.Total-1) {
		return errors.New("manifest 字段无效")
	}
	last := m.Size - m.Chunk*int64(m.Total-1)
	if last <= 0 || last > m.Chunk {
		return errors.New("manifest 的 size、chunk、total 不一致")
	}
	if len(m.Hashes) != m.Total {
		return fmt.Errorf("manifest 的 hashes 长度 %d 与 total %d 不一致", len(m.Hashes), m.Total)
	}
	// A missing hash would silently turn the per-part check into a no-op while
	// still counting the part as verified: a manifest copied before the task
	// finished must be re-copied, not merged with.
	for i, h := range m.Hashes {
		if h == nil {
			return fmt.Errorf("manifest 的第 %d 片没有哈希（清单在任务完成前就被拷走了），请拷贝完整的清单", i+1)
		}
	}
	return nil
}

// removeManifest deletes the manifest for name in dir, ignoring a missing file.
func removeManifest(dir, name string) error {
	err := os.Remove(filepath.Join(dir, name+manifestSuffix))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
