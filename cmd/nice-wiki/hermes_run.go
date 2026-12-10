package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
)

// prepareHermes 将内嵌的 Python、Hermes 和 Wiki 适配器解到只读运行时目录。
func prepareHermes(root string) (string, error) {
	files := bundle()
	if files == nil {
		return "", errors.New("用 make single 构建含 Hermes 的发布文件")
	}
	stamp, err := fs.ReadFile(files, "runtime/hermes-version")
	if err != nil {
		return "", errors.New("发布文件缺少 Hermes 运行时")
	}
	version := strings.TrimSpace(string(stamp))
	if !platform.ValidHash(version) {
		return "", errors.New("Hermes 运行时版本不合法")
	}
	target := filepath.Join(root, "runtime", "hermes-"+version)
	if info, err := os.Stat(filepath.Join(target, "wiki_worker.py")); err == nil && info.Mode().IsRegular() {
		return target, nil
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), ".hermes-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archive, err := files.Open("runtime/hermes.tar.gz")
	if err != nil {
		return "", err
	}
	defer archive.Close()
	reader, err := gzip.NewReader(archive)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	tarReader := tar.NewReader(reader)
	for {
		entry, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := entry.Name
		if entry.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || name == "." {
			return "", errors.New("Hermes 运行时归档路径不合法")
		}
		path := filepath.Join(staging, filepath.FromSlash(name))
		switch entry.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0700); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := writeFile(path, fs.FileMode(entry.Mode&0700)|0400, func(file *os.File) error {
				_, err := io.Copy(file, tarReader)
				return err
			}); err != nil {
				return "", err
			}
		default:
			return "", errors.New("Hermes 运行时归档含非普通文件")
		}
	}
	return target, os.Rename(staging, target)
}

type hermesEvent struct {
	Kind    string                       `json:"kind"`
	ID      string                       `json:"id,omitempty"`
	OK      bool                         `json:"ok,omitempty"`
	Visitor []maintenance.VisitorSummary `json:"visitor,omitempty"`
}

// superviseHermes 持有唯一子进程。信箱在 Wiki 进程持久化，进程退出后仍可重新领取。
func superviseHermes(ctx context.Context, settings settings, config hermesSettings, store *maintenance.Store, runtimeDirectory string) {
	bridge := newHermesBridge(settings, config, store)
	address, closeBridge, err := serveHermesBridge(ctx, bridge)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 维护接口启动失败")
		return
	}
	defer closeBridge()
	home := filepath.Join(settings.directory, "data", "maintenance", "hermes")
	if err := os.MkdirAll(home, 0700); err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 私有工作目录不可用")
		return
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 私有工作目录不可用")
		return
	}
	runtimeDirectory, err = filepath.EvalSymlinks(runtimeDirectory)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 运行时目录不可用")
		return
	}
	for ctx.Err() == nil {
		if err := runHermes(ctx, bridge, address, runtimeDirectory, home); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "Hermes 维护进程退出，待办信件已保留："+err.Error())
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func runHermes(parent context.Context, bridge *hermesBridge, address, runtimeDirectory, home string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer bridge.setRun(maintenance.Scope{}, "")
	command, err := hermesCommand(ctx, runtimeDirectory, home, address)
	if err != nil {
		return err
	}
	command.Dir = home
	command.Env = []string{
		"HOME=" + home, "HERMES_HOME=" + home, "TMPDIR=" + home, "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1",
		"PATH=" + filepath.Join(runtimeDirectory, "python", "bin"), "PYTHONPATH=" + filepath.Join(runtimeDirectory, "upstream"),
		"NW_MAINTENANCE_BRIDGE=" + address, "NW_MAINTENANCE_TOKEN=" + bridge.token, "NW_MAINTENANCE_MODEL=" + bridge.config.Model,
	}
	input, err := command.StdinPipe()
	if err != nil {
		return errors.New("创建 Hermes 输入通道失败")
	}
	output, err := command.StdoutPipe()
	if err != nil {
		return errors.New("创建 Hermes 回执通道失败")
	}
	command.Stderr = io.Discard
	if err = command.Start(); err != nil {
		return errors.New("启动受限 Hermes 进程失败")
	}
	defer func() { cancel(); _ = command.Wait() }()
	defer input.Close()
	events := make(chan hermesEvent, 8)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			var event hermesEvent
			if json.Unmarshal(scanner.Bytes(), &event) != nil {
				return
			}
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	select {
	case event, ok := <-events:
		if !ok || event.Kind != "ready" {
			return errors.New("Hermes 原生运行时未完成初始化")
		}
	case <-time.After(50 * time.Second):
		return errors.New("Hermes 原生运行时启动超时")
	case <-ctx.Done():
		return nil
	}
	fmt.Fprintln(os.Stderr, "Hermes 维护进程已就绪")
	wire := json.NewEncoder(input)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var scope maintenance.Scope
	var scopeChecked time.Time
	var runID string
	var visitorRun bool
	var visitorChecked time.Time
	var through, steered int64
	var runStarted, lastSteer time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case event, ok := <-events:
			if !ok {
				return errors.New("Hermes 回执通道已关闭")
			}
			if event.Kind == "done" && event.ID == runID {
				if !visitorRun {
					delay := 15 * time.Second
					if !event.OK {
						delay = time.Minute
					}
					if err := bridge.store.Yield(ctx, scope, through, delay); err != nil {
						return errors.New("归还本批待办失败")
					}
				}
				runID = ""
				visitorRun = false
				bridge.setRun(scope, "")
			}
		case <-bridge.store.Wake():
		case <-ticker.C:
		}
		if runID != "" && visitorRun {
			if time.Since(runStarted) > 35*time.Second {
				return errors.New("访客故障巡检超时")
			}
			continue
		}
		if runID != "" && time.Since(runStarted) > 5*time.Minute {
			_ = bridge.store.Yield(ctx, scope, through, time.Minute)
			return errors.New("本轮维护处理超时")
		}
		if runID == "" && time.Since(scopeChecked) > 10*time.Second {
			scopeChecked = time.Now()
			value, err := bridge.wiki.scope(ctx)
			if err != nil {
				scope = maintenance.Scope{}
			} else {
				scope = value
			}
		}
		if scope.SiteID == "" {
			continue
		}
		pending, err := bridge.store.Pending(ctx, scope)
		if err != nil {
			return errors.New("读取待办信箱失败")
		}
		if pending == 0 {
			if runID == "" && time.Since(visitorChecked) > 10*time.Second {
				visitorChecked = time.Now()
				review, err := bridge.store.ClaimVisitorReview(ctx, scope)
				if err != nil {
					return errors.New("读取访客故障摘要失败")
				}
				if len(review) != 0 {
					visitorRun = true
					runID = platform.NewIdentifier()
					runStarted = time.Now()
					bridge.setRun(scope, "visitor")
					if wire.Encode(hermesEvent{Kind: "start", ID: runID, Visitor: review}) != nil {
						return errors.New("发送访客故障巡检失败")
					}
				}
			}
			continue
		}
		if runID == "" {
			runID = platform.NewIdentifier()
			through, steered = pending, pending
			runStarted = time.Now()
			lastSteer = runStarted
			bridge.setRun(scope, "business")
			if wire.Encode(hermesEvent{Kind: "start", ID: runID}) != nil {
				return errors.New("发送维护任务失败")
			}
		} else if pending > steered && time.Since(lastSteer) > 5*time.Second {
			newGroup, err := bridge.store.HasNewGroup(ctx, scope, steered)
			if err != nil {
				return errors.New("读取新增故障组失败")
			}
			steered = pending
			if !newGroup {
				continue
			}
			lastSteer = time.Now()
			if wire.Encode(hermesEvent{Kind: "steer", ID: runID}) != nil {
				return errors.New("发送新邮件提醒失败")
			}
		}
	}
}
