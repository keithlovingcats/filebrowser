package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gtsteffaniak/filebrowser/backend/internal/relay"
	"github.com/gtsteffaniak/filebrowser/backend/internal/state"
	"github.com/gtsteffaniak/filebrowser/backend/internal/utils"
	"github.com/gtsteffaniak/filebrowser/backend/pkg/indexing"
)

// HTTP layer for the relay module (todo.md section 9 and 18.4). Handlers live
// here because withAdmin / withUser are package-private; all logic is in
// internal/relay. Download routes are admin-only; merge routes are login-only
// and check per-source permissions (FR-29).

var errRelayUnavailable = errors.New("relay 模块未初始化")

const relayDefaultDir = "/relay"

func relayManager() (*relay.Manager, error) {
	m := relay.Default()
	if m == nil {
		return nil, errRelayUnavailable
	}
	return m, nil
}

// relayErr maps a relay.Error to the (status, err) handler convention; the
// status is never zero because wrapHandler writes it verbatim.
func relayErr(err error) (int, error) {
	var re *relay.Error
	if errors.As(err, &re) {
		if re.Status <= 0 {
			return http.StatusInternalServerError, errors.New(re.Message)
		}
		return re.Status, errors.New(re.Message)
	}
	return http.StatusInternalServerError, err
}

// relayDecodeJSON reads a JSON body of at most 1 MiB into v. An empty body is
// fine (unlike the package-wide decodeJSON, which rejects it).
func relayDecodeJSON(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return &relay.Error{Status: http.StatusBadRequest, Message: "读取请求体失败"}
	}
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return &relay.Error{Status: http.StatusBadRequest, Message: "请求体不是合法的 JSON"}
	}
	return nil
}

// relayEnv resolves the source index and the caller's scope for it.
func relayEnv(d *Context, source string) (*indexing.Index, relay.Env, error) {
	idx := indexing.GetIndex(source)
	if idx == nil {
		return nil, relay.Env{}, &relay.Error{Status: http.StatusNotFound, Message: "source 不存在"}
	}
	if idx.Config.ReadOnly {
		return nil, relay.Env{}, &relay.Error{Status: http.StatusForbidden, Message: "source 是只读的"}
	}
	scope, err := d.User.GetScopeForSourceName(source)
	if err != nil {
		return nil, relay.Env{}, &relay.Error{Status: http.StatusForbidden, Message: "无法确定你在此 source 的范围"}
	}
	return idx, relay.Env{Idx: idx, UserScope: scope}, nil
}

// relayAccess enforces the per-path access rules on the relay directory, the
// same two checks ResourcePostHandler applies before creating files: on the
// index path, and on the symlink-resolved real path (DENY rules apply to the
// target of a link, not only to the link itself).
func relayAccess(d *Context, idx *indexing.Index, env relay.Env, dir string) error {
	clean, err := utils.SanitizePath(dir)
	if err != nil {
		return &relay.Error{Status: http.StatusBadRequest, Message: "目录无效"}
	}
	indexPath := utils.IndexPathFromNormalized(utils.JoinScopedIndexPath(env.UserScope, clean), true)
	if !state.AccessPermitted(idx.Path, indexPath, d.User.Username) {
		return &relay.Error{Status: http.StatusForbidden, Message: "没有权限访问目录 " + dir}
	}
	realDir, _, err := relay.ResolveDir(env.Idx, env.UserScope, dir)
	if err != nil {
		return &relay.Error{Status: http.StatusForbidden, Message: "目录不在允许的范围内"}
	}
	if !state.AccessPermittedAtRealPath(idx, d.User.Username, realDir, true) {
		return &relay.Error{Status: http.StatusForbidden, Message: "没有权限访问目录 " + dir}
	}
	return nil
}

// relayPerm requires a specific per-source file permission.
func relayPerm(d *Context, source string, want string) error {
	perms, err := effectiveFilePerms(d, source)
	if err != nil {
		return &relay.Error{Status: http.StatusForbidden, Message: "无法确定你在此 source 的权限"}
	}
	var ok bool
	var label string
	switch want {
	case "create":
		ok, label = perms.Create, "创建"
	case "delete":
		ok, label = perms.Delete, "删除"
	case "download":
		ok, label = perms.Download, "下载"
	}
	if !ok {
		return &relay.Error{Status: http.StatusForbidden, Message: "没有在此 source " + label + "文件的权限"}
	}
	return nil
}

// relayTaskEnv resolves the env and checks directory access for the existing
// task, so every operation re-validates against the current scope and rules.
func relayTaskEnv(d *Context, m *relay.Manager) (relay.Env, error) {
	st := m.Status()
	if st.State == relay.StateNone {
		return relay.Env{}, &relay.Error{Status: http.StatusConflict, Message: "没有任务"}
	}
	idx, env, err := relayEnv(d, st.Source)
	if err != nil {
		return relay.Env{}, err
	}
	if err := relayAccess(d, idx, env, st.Dir); err != nil {
		return relay.Env{}, err
	}
	return env, nil
}

type relayStartRequest struct {
	URL          string            `json:"url"`
	Headers      map[string]string `json:"headers"`
	Source       string            `json:"source"`
	Dir          string            `json:"dir"`
	Name         string            `json:"name"`
	ChunkSizeMB  int               `json:"chunkSizeMB"`
	ReserveMB    *int              `json:"reserveMB"` // nil = the D-03 default
	SafetyFactor float64           `json:"safetyFactor"`
	DryRun       bool              `json:"dryRun"`
}

func relayStartHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	var req relayStartRequest
	if err := relayDecodeJSON(r, &req); err != nil {
		return relayErr(err)
	}
	if strings.TrimSpace(req.URL) == "" {
		return http.StatusBadRequest, errors.New("下载链接不能为空")
	}
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	idx, env, err := relayEnv(d, req.Source)
	if err != nil {
		return relayErr(err)
	}
	if err = relayPerm(d, req.Source, "create"); err != nil {
		return relayErr(err)
	}
	if req.Dir == "" {
		req.Dir = relayDefaultDir
	}
	if err = relayAccess(d, idx, env, req.Dir); err != nil {
		return relayErr(err)
	}
	reserveMB := relay.DefaultReserveMB // omitted reserveMB means the D-03 default
	if req.ReserveMB != nil {
		reserveMB = *req.ReserveMB
	}
	res, err := m.Start(r.Context(), relay.StartOptions{
		URL:          strings.TrimSpace(req.URL),
		Headers:      req.Headers,
		Source:       req.Source,
		Dir:          req.Dir,
		Name:         req.Name,
		ChunkSizeMB:  req.ChunkSizeMB,
		ReserveMB:    reserveMB,
		SafetyFactor: req.SafetyFactor,
		DryRun:       req.DryRun,
		Env:          env,
	})
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, res)
}

func relayNextHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	env, err := relayTaskEnv(d, m)
	if err != nil {
		return relayErr(err)
	}
	part, err := m.Next(env)
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, map[string]any{"state": relay.StateDownloading, "current": part})
}

type relayConfirmRequest struct {
	StartNext bool `json:"startNext"`
}

func relayConfirmHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	var req relayConfirmRequest
	if err := relayDecodeJSON(r, &req); err != nil {
		return relayErr(err)
	}
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	env, err := relayTaskEnv(d, m)
	if err != nil {
		return relayErr(err)
	}
	if err = relayPerm(d, m.Status().Source, "delete"); err != nil {
		return relayErr(err)
	}
	res, err := m.Confirm(req.StartNext, env)
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, res)
}

type relayRetryRequest struct {
	Part int `json:"part"`
}

func relayRetryHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	var req relayRetryRequest
	if err := relayDecodeJSON(r, &req); err != nil {
		return relayErr(err)
	}
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	env, err := relayTaskEnv(d, m)
	if err != nil {
		return relayErr(err)
	}
	part, err := m.Retry(req.Part, env)
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, map[string]any{"state": relay.StateDownloading, "current": part})
}

type relayURLRequest struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

func relayURLHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	var req relayURLRequest
	if err := relayDecodeJSON(r, &req); err != nil {
		return relayErr(err)
	}
	if strings.TrimSpace(req.URL) == "" {
		return http.StatusBadRequest, errors.New("下载链接不能为空")
	}
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	env, err := relayTaskEnv(d, m)
	if err != nil {
		return relayErr(err)
	}
	// A present "headers" key replaces the stored headers; an absent key keeps them.
	if err := m.ChangeURL(r.Context(), strings.TrimSpace(req.URL), req.Headers, req.Headers != nil, env); err != nil {
		return relayErr(err)
	}
	st := m.Status()
	return RenderJSON(w, r, map[string]any{"state": st.State, "size": st.Size})
}

func relayCancelHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	// Cancel must keep working when the task's source or directory no longer
	// resolves (source removed or set read-only, scope changed): the single
	// task slot would stay occupied and Start would answer 409 forever. File
	// cleanup is best effort in that case (Manager.Cancel skips it).
	env, envErr := relayTaskEnv(d, m)
	if envErr == nil {
		if err = relayPerm(d, m.Status().Source, "delete"); err != nil {
			return relayErr(err)
		}
	}
	if err := m.Cancel(env); err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, map[string]any{"state": "cancelled"})
}

func relayStatusHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	return RenderJSON(w, r, m.Status())
}

type relayMergeRequest struct {
	Source             string   `json:"source"`
	Dir                string   `json:"dir"`
	Parts              []string `json:"parts"`
	OutputName         string   `json:"outputName"`
	DeleteParts        bool     `json:"deleteParts"`
	DeleteWhileMerging bool     `json:"deleteWhileMerging"`
	SkipManifestCheck  bool     `json:"skipManifestCheck"`
}

// relayMergeHandler is login-only (FR-29): anyone who may download from and
// create in the source may merge; deleting parts additionally needs delete.
func relayMergeHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	var req relayMergeRequest
	if err := relayDecodeJSON(r, &req); err != nil {
		return relayErr(err)
	}
	if len(req.Parts) == 0 {
		return http.StatusBadRequest, errors.New("没有选中分片")
	}
	if req.DeleteParts && req.DeleteWhileMerging {
		return http.StatusBadRequest, errors.New("deleteParts 和 deleteWhileMerging 不能同时为 true")
	}
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if req.Dir == "" {
		req.Dir = "/"
	}
	idx, env, err := relayEnv(d, req.Source)
	if err != nil {
		return relayErr(err)
	}
	for _, want := range []string{"download", "create"} {
		if err = relayPerm(d, req.Source, want); err != nil {
			return relayErr(err)
		}
	}
	if req.DeleteParts || req.DeleteWhileMerging {
		if err = relayPerm(d, req.Source, "delete"); err != nil {
			return relayErr(err)
		}
	}
	if err = relayAccess(d, idx, env, req.Dir); err != nil {
		return relayErr(err)
	}
	res, err := m.Merge(relay.MergeOptions{
		Source:             req.Source,
		Dir:                req.Dir,
		Parts:              req.Parts,
		OutputName:         req.OutputName,
		DeleteParts:        req.DeleteParts,
		DeleteWhileMerging: req.DeleteWhileMerging,
		SkipManifestCheck:  req.SkipManifestCheck,
		Username:           d.User.Username,
		Env:                env,
	})
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, res)
}

func relayMergeStatusHandler(w http.ResponseWriter, r *http.Request, d *Context) (int, error) {
	m, err := relayManager()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	res, err := m.MergeStatus(r.URL.Query().Get("id"), d.User.Username)
	if err != nil {
		return relayErr(err)
	}
	return RenderJSON(w, r, res)
}
