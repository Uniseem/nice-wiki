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
	return prepareRuntime(root, "hermes", "wiki_worker.py")
}

// preparePageIndex 将内嵌的 Python、PageIndex 和调用脚本解到只读运行时目录。
func preparePageIndex(root string) (string, error) {
	return prepareRuntime(root, "pageindex", "pageindex_worker.py")
}

// prepareRuntime 按版本把 runtime/<name>.tar.gz 解到 <root>/runtime/<name>-<版本>，已解好时直接复用。
func prepareRuntime(root, name, marker string) (string, error) {
	files := bundle()
	if files == nil {
		return "", errors.New("用 make single 构建含内嵌运行时的发布文件")
	}
	stamp, err := fs.ReadFile(files, "runtime/"+name+"-version")
	if err != nil {
		return "", fmt.Errorf("发布文件缺少 %s 运行时", name)
	}
	version := strings.TrimSpace(string(stamp))
	if !platform.ValidHash(version) {
		return "", fmt.Errorf("%s 运行时版本不合法", name)
	}
	target := filepath.Join(root, "runtime", name+"-"+version)
	if info, err := os.Stat(filepath.Join(target, marker)); err == nil && info.Mode().IsRegular() {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), "."+name+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archive, err := files.Open("runtime/" + name + ".tar.gz")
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
			return "", fmt.Errorf("%s 运行时归档路径不合法", name)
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
			return "", fmt.Errorf("%s 运行时归档含非普通文件", name)
		}
	}
	return target, os.Rename(staging, target)
}

type hermesEvent struct {
	Kind      string                       `json:"kind"`
	ID        string                       `json:"id,omitempty"`
	OK        bool                         `json:"ok,omitempty"`
	Text      string                       `json:"text,omitempty"`
	ChatID    string                       `json:"chatId,omitempty"`
	Delivered []string                     `json:"delivered,omitempty"`
	Visitor   []maintenance.VisitorSummary `json:"visitor,omitempty"`
}

var errHermesRestart = errors.New("管理员重启 Hermes")

// superviseHermes 持有唯一子进程。信箱在 Wiki 进程持久化，进程退出后仍可重新领取。
func superviseHermes(ctx context.Context, settings settings, config hermesSettings, store *maintenance.Store, console *maintenance.Console, runtimeDirectory string) {
	home := filepath.Join(settings.directory, "data", "maintenance", "hermes")
	if err := os.MkdirAll(home, 0700); err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 私有工作目录不可用")
		return
	}
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 私有工作目录不可用")
		return
	}
	runtimeDirectory, err = filepath.EvalSymlinks(runtimeDirectory)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 运行时目录不可用")
		return
	}
	bridge := newHermesBridge(settings, config, home, store, console)
	address, closeBridge, err := serveHermesBridge(ctx, bridge)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Hermes 维护接口启动失败")
		return
	}
	defer closeBridge()
	var lastScope maintenance.Scope
	lastConfigErr := ""
	first := true
	for ctx.Err() == nil {
		if !first && settings.hermesConfig != "" {
			reloaded, reloadErr := validateMaintenance(settings)
			if reloadErr != nil {
				console.SetStatus("unavailable")
				if reloadErr.Error() != lastConfigErr {
					lastConfigErr = reloadErr.Error()
					fmt.Fprintln(os.Stderr, lastConfigErr)
					if lastScope.SiteID != "" {
						console.Record(lastScope, maintenance.ConsoleEntry{Kind: "process", State: "failed", Text: lastConfigErr})
					}
				}
				select {
				case <-ctx.Done():
				case <-console.RestartRequested():
				case <-time.After(5 * time.Second):
				}
				continue
			}
			lastConfigErr = ""
			bridge.setConfig(reloaded)
		}
		first = false
		console.SetStatus("starting")
		err := runHermes(ctx, bridge, address, runtimeDirectory, home, &lastScope)
		if errors.Is(err, errHermesRestart) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			console.SetStatus("unavailable")
			fmt.Fprintln(os.Stderr, "Hermes 维护进程退出，待办信件已保留："+err.Error())
		}
		select {
		case <-ctx.Done():
		case <-console.RestartRequested():
		case <-time.After(5 * time.Second):
		}
	}
}

func runHermes(parent context.Context, bridge *hermesBridge, address, runtimeDirectory, home string, lastScope *maintenance.Scope) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer bridge.setRun(maintenance.Scope{}, "", "", "")
	command, err := hermesCommand(ctx, runtimeDirectory, home, address)
	if err != nil {
		return err
	}
	currentCfg := bridge.currentConfig()
	command.Dir = home
	command.Env = []string{
		"HOME=" + home, "HERMES_HOME=" + home, "TMPDIR=" + home, "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1",
		"PATH=" + filepath.Join(runtimeDirectory, "python", "bin"), "PYTHONPATH=" + filepath.Join(runtimeDirectory, "upstream"),
		"NW_MAINTENANCE_BRIDGE=" + address, "NW_MAINTENANCE_TOKEN=" + bridge.token, "NW_MAINTENANCE_MODEL=" + currentCfg.Model,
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
		scanner.Buffer(make([]byte, 4096), 128<<10)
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
	case <-bridge.console.RestartRequested():
		return errHermesRestart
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
	var scopeChecked, visitorChecked time.Time
	var lastScopeErr string
	var runID, source string
	var steeredChats []string
	var through, steered int64
	var runStarted, lastSteer time.Time
	interruptReason := "维护进程重启或退出，本轮已中断"
	defer func() {
		cancel()
		if runID != "" {
			bridge.setRun(maintenance.Scope{}, "", "", "")
			record, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = bridge.console.Finish(record, scope, runID, source, "interrupted", interruptReason, steeredChats, steeredChats)
		}
	}()
	start := func(id, origin, text string, visitor []maintenance.VisitorSummary) error {
		runID, source, runStarted = id, origin, time.Now()
		mode := "business"
		if origin == "visitor" {
			mode = "visitor"
		}
		bridge.console.SetStatus("running")
		bridge.setRun(scope, mode, runID, source)
		bridge.console.Record(scope, maintenance.ConsoleEntry{RunID: id, Kind: "run", Source: source, State: "running"})
		if wire.Encode(hermesEvent{Kind: "start", ID: id, Text: text, Visitor: visitor}) != nil {
			return errors.New("发送 Hermes 轮次失败")
		}
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-bridge.console.RestartRequested():
			interruptReason = "管理员强制重启 Hermes，本轮已中断"
			return errHermesRestart
		case event, ok := <-events:
			if !ok {
				return errors.New("Hermes 回执通道已关闭")
			}
			if event.Kind == "done" && runID != "" && event.ID == runID {
				state := "completed"
				summary := strings.TrimSpace(event.Text)
				if !event.OK {
					state = "failed"
					if modelErr := bridge.lastModelError(); modelErr != "" {
						summary = modelErr
					} else if summary == "" {
						summary = "维护模型未能完成本轮请求"
					}
				}
				if err := bridge.console.Finish(ctx, scope, runID, source, state, summary, steeredChats, event.Delivered); err != nil {
					return errors.New("记录 Hermes 轮次结果失败")
				}
				origin := source
				runID, source = "", ""
				steeredChats = nil
				bridge.setRun(scope, "", "", "")
				if origin == "mail" {
					delay := 15 * time.Second
					if !event.OK {
						delay = time.Minute
					}
					if err := bridge.store.Yield(ctx, scope, max(through, steered), delay); err != nil {
						return errors.New("归还本批待办失败")
					}
				}
				bridge.console.SetStatus("ready")
			}
		case <-bridge.store.Wake():
		case <-ticker.C:
		}
		if runID != "" && source == "visitor" {
			if time.Since(runStarted) > 35*time.Second {
				interruptReason = "访客故障巡检超时，本轮已中断"
				return errors.New("访客故障巡检超时")
			}
			continue
		}
		if runID != "" && time.Since(runStarted) > 5*time.Minute {
			interruptReason = "本轮维护处理超过 5 分钟，已自动中断"
			if source == "mail" {
				_ = bridge.store.Yield(ctx, scope, max(through, steered), time.Minute)
			}
			return errors.New("本轮维护处理超时")
		}
		if runID == "" && time.Since(scopeChecked) > 10*time.Second {
			scopeChecked = time.Now()
			if value, err := bridge.wiki.scope(ctx); err != nil {
				scope = maintenance.Scope{}
				bridge.console.SetStatus("unavailable")
				if err.Error() != lastScopeErr {
					lastScopeErr = err.Error()
					if lastScope != nil && lastScope.SiteID != "" {
						bridge.console.Record(*lastScope, maintenance.ConsoleEntry{Kind: "process", State: "failed", Text: lastScopeErr})
					}
				}
			} else {
				lastScopeErr = ""
				if lastScope != nil {
					*lastScope = value
				}
				if value != scope {
					if err = bridge.console.InterruptOrphanedChat(ctx, value); err != nil {
						return errors.New("恢复维护消息队列失败")
					}
					bridge.console.Record(value, maintenance.ConsoleEntry{Kind: "process", State: "ready"})
				}
				scope = value
				bridge.console.SetStatus("ready")
			}
		}
		if scope.SiteID == "" {
			continue
		}
		message, err := bridge.console.Claim(ctx, scope)
		if err != nil {
			return errors.New("领取维护消息失败")
		}
		if message.ID != "" {
			if runID == "" {
				if err = start(message.ID, "chat", message.Text, nil); err != nil {
					return err
				}
			} else {
				steeredChats = append(steeredChats, message.ID)
				if wire.Encode(hermesEvent{Kind: "steer", ID: runID, ChatID: message.ID, Text: message.Text}) != nil {
					return errors.New("发送管理员消息引导失败")
				}
				bridge.console.Record(scope, maintenance.ConsoleEntry{RunID: message.ID, Kind: "run", Source: "chat", State: "steering", Target: runID})
			}
			continue
		}
		if source == "chat" || len(steeredChats) > 0 {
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
					if err = start(platform.NewIdentifier(), "visitor", "", review); err != nil {
						return err
					}
				}
			}
			continue
		}
		if runID == "" {
			through, steered = pending, pending
			lastSteer = time.Now()
			if err = start(platform.NewIdentifier(), "mail", "", nil); err != nil {
				return err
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
