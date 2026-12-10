package transport

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 远端由部署者配置。rclone 的 crypt 后端在传输前加密归档，底层可用 S3 或 WebDAV。
func copyBackupRemote(ctx context.Context, remote, archive, object string) string {
	name, _, ok := strings.Cut(remote, ":")
	if !ok || name == "" || name[0] == '-' || strings.ContainsAny(name, "/\\\r\n") {
		return "invalid"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	listed, err := exec.CommandContext(ctx, "rclone", "listremotes", "--json").Output()
	if err != nil {
		return "unavailable"
	}
	type remoteInfo struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	var options []remoteInfo
	if json.Unmarshal(listed, &options) != nil {
		return "unavailable"
	}
	if !slices.ContainsFunc(options, func(item remoteInfo) bool { return item.Name == name && item.Type == "crypt" }) {
		return "invalid"
	}

	target := remote
	if !strings.HasSuffix(target, ":") {
		target = strings.TrimRight(target, "/") + "/"
	}
	if err := exec.CommandContext(ctx, "rclone", "copyto", "--immutable", "--", archive, target+object).Run(); err != nil {
		return "failed"
	}
	return "copied"
}

func writeBackupManifest(path string, manifest backupManifest) error {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	temp := path + ".pending"
	defer os.Remove(temp)
	if err = os.WriteFile(temp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func readBackupManifest(dir string) (backupManifest, error) {
	var manifest backupManifest
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return manifest, err
	}
	err = json.Unmarshal(raw, &manifest)
	return manifest, err
}

// 待同步状态随归档保存，站点启动会继续处理尚未传完的归档。
func (s *server) runRemoteBackups(ctx context.Context) {
	remote := strings.TrimSpace(os.Getenv("NW_BACKUP_RCLONE_REMOTE"))
	if remote == "" {
		return
	}
	for {
		entries, _ := os.ReadDir(s.backupRoot())
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(s.backupRoot(), entry.Name())
			manifest, err := readBackupManifest(dir)
			if err != nil || manifest.RemoteStatus != "pending" || manifest.BackupID != entry.Name() {
				continue
			}
			manifest.RemoteStatus = copyBackupRemote(ctx, remote, filepath.Join(dir, "backup.tar.gz"), manifest.BackupID+".tar.gz")
			if ctx.Err() != nil {
				return
			}
			if err := writeBackupManifest(filepath.Join(dir, "manifest.json"), manifest); err != nil {
				os.Stderr.WriteString("备份远端状态写入失败\n")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.app.remoteWake:
		}
	}
}
