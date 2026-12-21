package updater

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	bridgeStatusLimit  = 8192
	bridgeBackupsLimit = 65536
	bridgeBackupsMax   = 8
)

var errUnsafeBridgeFile = errors.New("unsafe bridge file")

func (s *Service) bridgePath(name string) string {
	return filepath.Join(s.requestDir, name)
}

// readBridgeFile reads a root-updater-owned spool file defensively: regular
// file only, never group/world writable, bounded size, and owned by root or
// (deliberate relaxation) the gateway's own effective uid unless the operator
// sets BridgeTrustNonRoot. The lstat/fstat comparison rejects a swapped path.
func (s *Service) readBridgeFile(path string, limit int64) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() || linfo.Mode().Perm()&0o022 != 0 {
		return nil, errUnsafeBridgeFile
	}
	if !s.opts.BridgeTrustNonRoot {
		uid, ok := fileOwner(linfo)
		if !ok || (uid != 0 && uid != os.Geteuid()) {
			return nil, errUnsafeBridgeFile
		}
	}
	if linfo.Size() > limit {
		return nil, errUnsafeBridgeFile
	}
	f, err := os.Open(path) //nolint:gosec // G304: path 来自 bridgePath 的固定文件名
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, errUnsafeBridgeFile
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errUnsafeBridgeFile
	}
	return data, nil
}

func (s *Service) bridgeStatus() Installation {
	data, err := s.readBridgeFile(s.bridgePath("status.json"), bridgeStatusLimit)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return idleInstallation()
		}
		return Installation{State: "unavailable"}
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil || payload == nil {
		return Installation{State: "unavailable"}
	}
	state := isStringValue(payload["state"])
	if !validVisibleStates[state] {
		return Installation{State: "unavailable"}
	}
	return Installation{
		State:     state,
		Version:   truncateRunes(isStringValue(payload["version"]), 32),
		Message:   truncateRunes(isStringValue(payload["message"]), 240),
		UpdatedAt: truncateRunes(isStringValue(payload["updated_at"]), 32),
	}
}

func (s *Service) bridgeRequestExists() bool {
	_, err := os.Lstat(s.bridgePath("request.json"))
	return err == nil
}

func (s *Service) installationStatus() (bool, Installation) {
	switch s.mode {
	case modeDisabled:
		return false, idleInstallation()
	case modeBridge:
		inst := s.bridgeStatus()
		if s.bridgeRequestExists() && !isActiveState(inst.State) {
			// A pending request with no active worker yet is queued.
			inst = Installation{State: "queued", Version: inst.Version}
		}
		return true, inst
	default:
		return true, readLocalStatus(s.root)
	}
}

// bridgeBackups reads the root updater's backup inventory (backups.json next
// to status.json). When the file is missing or untrusted the list is empty;
// rollback then reports that no complete backup exists.
func (s *Service) bridgeBackups() []BackupInfo {
	out := []BackupInfo{}
	data, err := s.readBridgeFile(s.bridgePath("backups.json"), bridgeBackupsLimit)
	if err != nil {
		return out
	}
	var doc struct {
		Backups []json.RawMessage `json:"backups"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Backups == nil {
		return out
	}
	for i, raw := range doc.Backups {
		if i >= bridgeBackupsMax {
			break
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			continue
		}
		version := isStringValue(m["version"])
		if !numericVerRE.MatchString(version) || !IsStableTag("v"+version) {
			continue
		}
		files := 0
		if f, ok := m["files"].(float64); ok && f > 0 {
			files = int(f)
		}
		sizeMB := 0.0
		if f, ok := m["size_mb"].(float64); ok && f > 0 {
			sizeMB = f
		}
		complete, _ := m["complete"].(bool)
		out = append(out, BackupInfo{
			Version:    version,
			DirVersion: isStringValue(m["dir_version"]),
			CreatedAt:  isStringValue(m["created_at"]),
			Files:      files,
			Complete:   complete,
			Reason:     isStringValue(m["reason"]),
			SizeMB:     sizeMB,
			Source:     "systemd",
		})
	}
	return out
}

func busyError() error { return &RequestError{Message: "已有更新任务正在运行"} }

// enqueueBridge writes the root updater's request.json atomically-exclusively.
// Only the documented fields are written; no URLs, headers or tokens.
func (s *Service) enqueueBridge(action, version, message string) (QueuedResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return QueuedResponse{}, &RequestError{Message: "服务正在关闭"}
	}
	if s.installing {
		return QueuedResponse{}, busyError()
	}
	if s.bridgeRequestExists() || isActiveState(s.bridgeStatus().State) {
		return QueuedResponse{}, busyError()
	}
	fields := map[string]any{
		"version":      version,
		"requested_at": s.opts.Now().Format(statusTimeLayout),
		"pid":          os.Getpid(),
		"port":         s.port,
		"root":         s.root,
		"action":       action,
		"tag":          "v" + version,
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return QueuedResponse{}, &RequestError{Message: "提交更新任务失败"}
	}
	path := s.bridgePath("request.json")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: path 来自 bridgePath 的固定文件名
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return QueuedResponse{}, busyError()
		}
		return QueuedResponse{}, &RequestError{Message: "提交更新任务失败"}
	}
	fail := func() (QueuedResponse, error) {
		_ = f.Close()
		_ = os.Remove(path)
		return QueuedResponse{}, &RequestError{Message: "提交更新任务失败"}
	}
	if _, err := f.Write(body); err != nil {
		return fail()
	}
	if err := f.Sync(); err != nil {
		return fail()
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return QueuedResponse{}, &RequestError{Message: "提交更新任务失败"}
	}
	return QueuedResponse{OK: true, State: "queued", Version: version, Message: message}, nil
}
