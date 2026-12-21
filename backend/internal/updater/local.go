package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	statusFileName     = "status.json"
	backupMetaFileName = "backup.json"
	backupPrefix       = "backup-"
	maxChecksumsBytes  = 4 << 20
	maxAssetBytes      = 512 << 20
	statusVersionMax   = 32
	statusMessageMax   = 240
	bridgeStatusLegacy = false
)

var _ = bridgeStatusLegacy

// localError is a user-facing, URL-free local install failure.
type localError struct{ msg string }

func (e *localError) Error() string { return e.msg }

func localErr(msg string) error { return &localError{msg: msg} }

func localErrorText(err error) string {
	var le *localError
	if errors.As(err, &le) {
		return truncateRunes(le.msg, statusMessageMax)
	}
	if errors.Is(err, context.Canceled) {
		return "更新已取消"
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return "请求超时"
	}
	return "内部错误"
}

func (s *Service) updatesDir() string { return filepath.Join(s.root, "updates") }
func (s *Service) localStatusPath() string {
	return filepath.Join(s.updatesDir(), statusFileName)
}

type localStatusFile struct {
	State     string `json:"state"`
	Version   string `json:"version"`
	Message   string `json:"message"`
	UpdatedAt string `json:"updated_at"`
}

type localBackupMeta struct {
	Version          string   `json:"version"`
	InstalledVersion string   `json:"installed_version"`
	CreatedAt        string   `json:"created_at"`
	File             string   `json:"file"`
	SHA256           string   `json:"sha256"`
	SizeBytes        int64    `json:"size_bytes"`
	Mode             uint32   `json:"mode"`
	Files            []string `json:"files"`
}

// atomicWriteFile writes data to a same-directory temp file, fsyncs it and
// renames it into place. perm is applied before the rename.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *Service) writeLocalStatus(state, version, message string) error {
	if !validVisibleStates[state] {
		return fmt.Errorf("invalid update state")
	}
	if err := os.MkdirAll(s.updatesDir(), 0o700); err != nil {
		return err
	}
	payload := localStatusFile{
		State:     state,
		Version:   truncateRunes(version, statusVersionMax),
		Message:   truncateRunes(message, statusMessageMax),
		UpdatedAt: s.opts.Now().Format(statusTimeLayout),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return atomicWriteFile(s.localStatusPath(), body, 0o600)
}

// readLocalStatus mirrors portable.status(): unreadable, malformed or
// unknown-state files read as idle and never fail the /updates response.
func readLocalStatus(root string) Installation {
	data, err := os.ReadFile(filepath.Join(root, "updates", statusFileName)) //nolint:gosec // G304: root 固定为应用根目录的 updates/
	if err != nil {
		return idleInstallation()
	}
	var p localStatusFile
	if err := json.Unmarshal(data, &p); err != nil {
		return idleInstallation()
	}
	if !validVisibleStates[p.State] {
		return idleInstallation()
	}
	return Installation{
		State:   p.State,
		Version: truncateRunes(p.Version, statusVersionMax),
		Message: truncateRunes(p.Message, statusMessageMax),
	}
}

func readBackupMeta(dir string) (localBackupMeta, bool) {
	var meta localBackupMeta
	path := filepath.Join(dir, backupMetaFileName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return meta, false
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: 备份目录由 listLocalBackups 的受限扫描得出
	if err != nil {
		return meta, false
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, false
	}
	return meta, true
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: 同上，来自受控备份目录
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkLocalBackup decides whether a backup folder is safe to restore. Any
// half-written backup (missing meta/file, wrong folder version, short file or
// checksum mismatch) is rejected with a short reason.
func checkLocalBackup(dir, dirVersion string) (bool, string) {
	meta, ok := readBackupMeta(dir)
	if !ok {
		return false, "备份缺少可解析的 backup.json"
	}
	if meta.InstalledVersion != dirVersion {
		return false, "备份记录的版本与目录名不一致"
	}
	if meta.Version == "" || !numericVerRE.MatchString(meta.Version) || !IsStableTag("v"+meta.Version) {
		return false, "备份里的版本无效"
	}
	if len(meta.Files) == 0 {
		return false, "备份文件数为 0"
	}
	for _, rel := range meta.Files {
		if !isSafeAssetName(rel) {
			return false, "备份文件列表无效"
		}
		info, err := os.Lstat(filepath.Join(dir, rel))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false, "备份缺少文件 " + rel
		}
	}
	if !isSafeAssetName(meta.File) {
		return false, "备份文件列表无效"
	}
	present := false
	for _, rel := range meta.Files {
		if rel == meta.File {
			present = true
			break
		}
	}
	if !present {
		return false, "备份文件列表无效"
	}
	savedPath := filepath.Join(dir, meta.File)
	info, err := os.Lstat(savedPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false, "备份缺少文件 " + meta.File
	}
	if meta.SizeBytes > 0 && info.Size() != meta.SizeBytes {
		return false, "备份文件大小不一致"
	}
	sum, err := fileSHA256(savedPath)
	if err != nil {
		return false, "备份缺少文件 " + meta.File
	}
	if !strings.EqualFold(sum, meta.SHA256) {
		return false, "备份文件校验失败"
	}
	return true, ""
}

func folderSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func roundSizeMB(bytes int64) float64 {
	return math.Round(float64(bytes)/(1024*1024)*10) / 10
}

// listLocalBackups returns every backup-<dir_version> folder, newest first.
// Incomplete folders are still listed (complete=false + reason) so the panel
// can show why they cannot be restored.
func listLocalBackups(root string) []BackupInfo {
	out := []BackupInfo{}
	dir := filepath.Join(root, "updates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	type entryRow struct {
		info BackupInfo
		mod  time.Time
	}
	rows := make([]entryRow, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, backupPrefix) {
			continue
		}
		dirVersion := strings.TrimPrefix(name, backupPrefix)
		if !numericVerRE.MatchString(dirVersion) || !IsStableTag("v"+dirVersion) {
			continue
		}
		fi, ierr := e.Info()
		if ierr != nil {
			continue
		}
		bdir := filepath.Join(dir, name)
		meta, hasMeta := readBackupMeta(bdir)
		bi := BackupInfo{
			DirVersion: dirVersion,
			CreatedAt:  fi.ModTime().Local().Format(statusTimeLayout),
			SizeMB:     roundSizeMB(folderSize(bdir)),
			Source:     "local",
		}
		if hasMeta {
			bi.Version = meta.Version
			bi.Files = len(meta.Files)
		}
		bi.Complete, bi.Reason = checkLocalBackup(bdir, dirVersion)
		rows = append(rows, entryRow{info: bi, mod: fi.ModTime()})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].mod.Equal(rows[j].mod) {
			return rows[i].info.DirVersion > rows[j].info.DirVersion
		}
		return rows[i].mod.After(rows[j].mod)
	})
	for _, r := range rows {
		out = append(out, r.info)
	}
	return out
}

// findLocalBackup returns the newest complete backup whose restore target is
// version.
func findLocalBackup(root, version string) (string, bool) {
	for _, b := range listLocalBackups(root) {
		if b.Complete && b.Version == version {
			return filepath.Join(root, "updates", backupPrefix+b.DirVersion), true
		}
	}
	return "", false
}

// pruneLocalBackups keeps the newest keep backup folders and deletes the rest,
// returning the deleted dir_version names. Failures are intentionally swallowed
// (cleanup must not fail a successful update).
func pruneLocalBackups(root string, keep int) []string {
	if keep < 0 {
		keep = 0
	}
	updates := filepath.Join(root, "updates")
	entries, err := os.ReadDir(updates)
	if err != nil {
		return nil
	}
	type cand struct {
		path       string
		name       string
		dirVersion string
		mod        time.Time
	}
	cands := []cand{}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), backupPrefix) {
			continue
		}
		dirVersion := strings.TrimPrefix(e.Name(), backupPrefix)
		if !numericVerRE.MatchString(dirVersion) || !IsStableTag("v"+dirVersion) {
			continue
		}
		fi, ierr := e.Info()
		if ierr != nil {
			continue
		}
		cands = append(cands, cand{
			path:       filepath.Join(updates, e.Name()),
			name:       e.Name(),
			dirVersion: dirVersion,
			mod:        fi.ModTime(),
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].mod.Equal(cands[j].mod) {
			return cands[i].name > cands[j].name
		}
		return cands[i].mod.After(cands[j].mod)
	})
	var pruned []string
	for i := keep; i < len(cands); i++ {
		if err := os.RemoveAll(cands[i].path); err == nil {
			pruned = append(pruned, cands[i].dirVersion)
		}
	}
	return pruned
}

// createLocalBackup copies the current executable into
// updates/backup-<targetVersion>/ and records the previous version, hash,
// size and mode. backup.json is written last, so a partial copy is never
// complete.
func (s *Service) createLocalBackup(prevVersion, targetVersion string, info os.FileInfo) error {
	updates := s.updatesDir()
	if err := os.MkdirAll(updates, 0o700); err != nil {
		return err
	}
	bdir := filepath.Join(updates, backupPrefix+targetVersion)
	if err := os.RemoveAll(bdir); err != nil {
		return err
	}
	if err := os.Mkdir(bdir, 0o700); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(bdir)
		}
	}()

	src, err := os.Open(s.targetPath)
	if err != nil {
		return err
	}
	dstPath := filepath.Join(bdir, s.assetName)
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: dstPath 由受限的 release 资产名拼出
	if err != nil {
		_ = src.Close()
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), src)
	closeSrcErr := src.Close()
	syncErr := dst.Sync()
	closeDstErr := dst.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeSrcErr != nil {
		return closeSrcErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeDstErr != nil {
		return closeDstErr
	}
	if n != info.Size() || n == 0 {
		return fmt.Errorf("short backup copy")
	}
	meta := localBackupMeta{
		Version:          prevVersion,
		InstalledVersion: targetVersion,
		CreatedAt:        s.opts.Now().Format(statusTimeLayout),
		File:             s.assetName,
		SHA256:           hex.EncodeToString(h.Sum(nil)),
		SizeBytes:        n,
		Mode:             uint32(info.Mode().Perm()),
		Files:            []string{s.assetName},
	}
	body, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWriteFile(filepath.Join(bdir, backupMetaFileName), body, 0o600); err != nil {
		return err
	}
	ok = true
	return nil
}

// atomicReplaceFile copies src into a temp file next to dest (preserving mode)
// and renames it over dest. On Unix this is an atomic replacement. Windows
// cannot replace a running executable; os.Rename then fails and the failure is
// reported as a failed update (the backup stays intact).
func atomicReplaceFile(src, dest string, mode os.FileMode) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: 按当前规范应用目录权限一致
		return err
	}
	in, err := os.Open(src) //nolint:gosec // G304: src 是下载到 updates/ 的临时文件
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(dir, ".muxpool2api-update-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode.Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func classifyDownloadError(ctx context.Context, stage string, err error) error {
	if errors.Is(err, ErrResponseTooLarge) {
		return localErr(stage + "：文件过大")
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return localErr("更新已取消")
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return localErr(stage + "：请求超时")
	}
	return localErr(stage + "：网络错误")
}

func downloadBytes(ctx context.Context, client *http.Client, urlStr, stage string, limit int64, timeout time.Duration) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, localErr(stage + "：地址无效")
	}
	req.Header.Set("User-Agent", "muxpool2api-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyDownloadError(ctx, stage, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, localErr(fmt.Sprintf("%s（HTTP %d）", stage, resp.StatusCode))
	}
	data, err := readLimited(resp.Body, limit)
	if err != nil {
		return nil, classifyDownloadError(ctx, stage, err)
	}
	return data, nil
}

func downloadAssetToFile(ctx context.Context, client *http.Client, urlStr, dest, stage string, limit int64, timeout time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", localErr(stage + "：地址无效")
	}
	req.Header.Set("User-Agent", "muxpool2api-updater")
	resp, err := client.Do(req)
	if err != nil {
		return "", classifyDownloadError(ctx, stage, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", localErr(fmt.Sprintf("%s（HTTP %d）", stage, resp.StatusCode))
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: dest 由受限的下载文件名拼出
	if err != nil {
		return "", localErr("写入更新包失败")
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	if copyErr != nil {
		_ = f.Close()
		_ = os.Remove(dest)
		return "", classifyDownloadError(ctx, stage, copyErr)
	}
	if n > limit {
		_ = f.Close()
		_ = os.Remove(dest)
		return "", localErr(stage + "：文件过大")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(dest)
		return "", localErr("写入更新包失败")
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dest)
		return "", localErr("写入更新包失败")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// parseChecksums parses GNU sha256sum output ("<64 hex>  <name>" / " *<name>").
func parseChecksums(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) != 64 {
			continue
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		out[name] = strings.ToLower(fields[0])
	}
	return out
}

func (s *Service) enqueueLocalInstall(target string) (QueuedResponse, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return QueuedResponse{}, &RequestError{Message: "服务正在关闭"}
	}
	if s.installing || isActiveState(readLocalStatus(s.root).State) {
		s.mu.Unlock()
		return QueuedResponse{}, busyError()
	}
	s.installing = true
	s.wg.Add(1)
	ctx := s.ctx
	s.mu.Unlock()

	if err := s.writeLocalStatus("queued", target, "更新任务已排队"); err != nil {
		s.mu.Lock()
		s.installing = false
		s.mu.Unlock()
		s.wg.Done()
		return QueuedResponse{}, &RequestError{Message: "无法写入更新状态"}
	}
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.installing = false
			s.mu.Unlock()
		}()
		if err := s.runLocalInstall(ctx, target); err != nil && s.opts.Logf != nil {
			s.opts.Logf("updater: local install failed: %s", localErrorText(err))
		}
	}()
	return QueuedResponse{OK: true, State: "queued", Version: target, Message: "更新任务已排队"}, nil
}

func (s *Service) enqueueLocalRollback(target string) (QueuedResponse, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return QueuedResponse{}, &RequestError{Message: "服务正在关闭"}
	}
	if s.installing || isActiveState(readLocalStatus(s.root).State) {
		s.mu.Unlock()
		return QueuedResponse{}, busyError()
	}
	s.installing = true
	s.wg.Add(1)
	ctx := s.ctx
	s.mu.Unlock()

	if err := s.writeLocalStatus("queued", target, "回退任务已排队"); err != nil {
		s.mu.Lock()
		s.installing = false
		s.mu.Unlock()
		s.wg.Done()
		return QueuedResponse{}, &RequestError{Message: "无法写入更新状态"}
	}
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.installing = false
			s.mu.Unlock()
		}()
		if err := s.runLocalRollback(ctx, target); err != nil && s.opts.Logf != nil {
			s.opts.Logf("updater: local rollback failed: %s", localErrorText(err))
		}
	}()
	return QueuedResponse{OK: true, State: "queued", Version: target, Message: "回退任务已排队"}, nil
}

func (s *Service) runLocalInstall(ctx context.Context, version string) (runErr error) {
	defer func() {
		if runErr != nil {
			_ = s.writeLocalStatus("failed", version, localErrorText(runErr))
		}
	}()
	if !IsNewer(version, s.checker.CurrentVersion()) {
		return localErr("目标版本无效或不高于当前版本")
	}
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	if err := s.writeLocalStatus("downloading", version, "正在下载更新..."); err != nil {
		return localErr("无法写入更新状态")
	}
	stage := filepath.Join(s.updatesDir(), version)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return localErr("无法创建更新目录")
	}
	defer func() { _ = os.RemoveAll(stage) }()

	client, cleanup := clientFor(s.opts.Client, s.checker.proxyURL())
	defer cleanup()

	tag := "v" + version
	base := strings.TrimRight(s.downloadBase, "/")
	sumsURL := base + "/" + url.PathEscape(tag) + "/SHA256SUMS"
	assetURL := base + "/" + url.PathEscape(tag) + "/" + url.PathEscape(s.assetName)

	sums, err := downloadBytes(ctx, client, sumsURL, "下载校验文件失败", maxChecksumsBytes, s.opts.DownloadTimeout)
	if err != nil {
		return err
	}
	expected, ok := parseChecksums(sums)[s.assetName]
	if !ok {
		return localErr("校验文件缺少 " + s.assetName)
	}
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	partPath := filepath.Join(stage, s.assetName+".part")
	got, err := downloadAssetToFile(ctx, client, assetURL, partPath, "下载更新包失败", maxAssetBytes, s.opts.DownloadTimeout)
	if err != nil {
		return err
	}
	if err := s.writeLocalStatus("verifying", version, "正在校验更新包..."); err != nil {
		return localErr("无法写入更新状态")
	}
	if !strings.EqualFold(got, expected) {
		return localErr("更新包 SHA256 校验失败")
	}
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	info, err := os.Lstat(s.targetPath)
	if err != nil || !info.Mode().IsRegular() {
		return localErr("当前程序文件不存在")
	}
	prev, ok := normalizeTarget(s.checker.CurrentVersion())
	if !ok {
		return localErr("当前版本无效，无法备份")
	}
	if err := s.writeLocalStatus("backing_up", version, "正在备份当前版本..."); err != nil {
		return localErr("无法写入更新状态")
	}
	if err := s.createLocalBackup(prev, version, info); err != nil {
		return localErr("备份当前版本失败：" + localErrorText(err))
	}
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	if err := s.writeLocalStatus("applying", version, "正在应用更新..."); err != nil {
		return localErr("无法写入更新状态")
	}
	if err := atomicReplaceFile(partPath, s.targetPath, info.Mode().Perm()); err != nil {
		return localErr("替换程序文件失败")
	}
	if err := s.writeLocalStatus("succeeded", version, "已更新到 "+version); err != nil {
		return localErr("无法写入更新状态")
	}
	pruneLocalBackups(s.root, s.keepBackups())
	return nil
}

func (s *Service) runLocalRollback(ctx context.Context, version string) (runErr error) {
	defer func() {
		if runErr != nil {
			_ = s.writeLocalStatus("failed", version, localErrorText(runErr))
		}
	}()
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	backupDir, ok := findLocalBackup(s.root, version)
	if !ok {
		return localErr(fmt.Sprintf("没有可回退到 %s 的完整备份", version))
	}
	meta, ok := readBackupMeta(backupDir)
	if !ok {
		return localErr("备份缺少可解析的 backup.json")
	}
	if err := s.writeLocalStatus("restoring", version, "正在回退到 "+version+"..."); err != nil {
		return localErr("无法写入更新状态")
	}
	mode := os.FileMode(meta.Mode) & os.ModePerm
	if mode == 0 {
		mode = 0o755
	}
	if err := ctx.Err(); err != nil {
		return localErr("更新已取消")
	}
	if err := atomicReplaceFile(filepath.Join(backupDir, meta.File), s.targetPath, mode); err != nil {
		return localErr("替换程序文件失败")
	}
	if err := s.writeLocalStatus("restored", version, "已回退到 "+version); err != nil {
		return localErr("无法写入更新状态")
	}
	_ = os.RemoveAll(filepath.Join(s.updatesDir(), version))
	pruneLocalBackups(s.root, s.keepBackups())
	return nil
}
