package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

// 运行状态读取参数。
const (
	readRuntimeBudget = 2 * time.Second
	runtimeCacheTTL   = time.Second
)

type cacheEntry struct {
	view   platform.RuntimeView
	readAt time.Time
}

var runtimeCache sync.Map // SiteConfigClient指针 -> cacheEntry

// NewWriteContext 为已校验的后台配置建立一个最多30秒的当前安全写窗口。
// 每次外部IO后的本域确认仍由调用方重新取窗口，不能复用旧权威快照。
func NewWriteContext(ctx context.Context, config platform.WriteWindowConfig) (context.Context, platform.RuntimeView, context.CancelFunc, error) {
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	if op, ok := platform.OperationContextFrom(work); ok {
		deadline, _ := work.Deadline()
		op.Deadline = deadline.UTC().Format(time.RFC3339Nano)
		work = platform.WithOperationContext(work, op)
	}
	view, err := config(work)
	if err != nil {
		cancel()
		return nil, view, nil, err
	}
	if view.DataEpoch == "" {
		cancel()
		return nil, view, nil, platform.NewError(platform.CodeDependencyUnavailable, true, "运行权威数据代次未知")
	}
	if !view.Running() {
		cancel()
		return nil, view, nil, platform.NewError(platform.CodeLocked, true, "维护期间不接受后台写入")
	}
	return work, view, cancel, nil
}

// CachedRuntime 让使用同一短期缓存的服务共享运行状态读取方式。
func CachedRuntime(client platform.SiteConfigClient) platform.WriteWindowConfig {
	return func(ctx context.Context) (platform.RuntimeView, error) {
		return ReadRuntime(ctx, client)
	}
}

type recoveryTaskKey struct{}
type recoveryTask struct{ module, name string }

// RunRecoveryLoop 串行执行本域恢复批次；未知权威暂停，永久错误交还进程装配。
func RunRecoveryLoop(ctx context.Context, config platform.RecoveryLoopConfig) error {
	if config.AdmitBatch == nil {
		config.AdmitBatch = func(ctx context.Context) (context.Context, func(), error) { return ctx, func() {}, nil }
	}
	if config.PollMillis < 100 || config.PollMillis > 60000 || config.Runtime == nil || config.Recover == nil {
		return platform.NewError(platform.CodeValidation, false, "恢复循环参数未装配")
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		scoped, release, admitErr := config.AdmitBatch(ctx)
		var err error
		if admitErr != nil {
			err = admitErr
		} else {
			work, view, cancel, windowErr := NewWriteContext(scoped, config.Runtime)
			err = windowErr
			if err == nil {
				err = config.Recover(work)
				cancel()
				if task, ok := ctx.Value(recoveryTaskKey{}).(recoveryTask); ok && err != nil && ctx.Err() == nil {
					fault := maintenance.FromError(task.module, task.name, "", err)
					if fault.Code != platform.CodeLocked && fault.Code != platform.CodeCancelled && fault.Code != platform.CodeVersionMismatch {
						// 连续的轮询故障每分钟归并一次，业务任务另用自身操作号发信。
						operation := platform.HashBytes([]byte(task.name + "/" + time.Now().UTC().Truncate(time.Minute).Format(time.RFC3339)))
						maintenance.Report(platform.OperationContext{OperationID: operation, DataEpoch: view.DataEpoch,
							Actor: platform.AuthContext{SiteID: "system"}}, fault)
					}
				}
			}
			release()
		}
		if ctx.Err() != nil {
			return nil
		}
		// 数据代次变化时停止处理，其余错误只影响本批。
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeVersionMismatch {
			return err
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintf(os.Stderr, "恢复循环批次失败：%v\n", err)
		}
		timer := time.NewTimer(time.Duration(config.PollMillis) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// ReadRuntime 读取site-config权威运行状态；结果最多缓存1秒，
// 读取截止≤2秒；site-config不可达返回DEPENDENCY_UNAVAILABLE。
func ReadRuntime(ctx context.Context, client platform.SiteConfigClient) (_ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	try.RejectIf(client == nil, platform.CodeValidation, false, "site-config客户端缺失")
	if cached, ok := runtimeCache.Load(client); ok {
		entry := cached.(cacheEntry)
		if time.Since(entry.readAt) < runtimeCacheTTL {
			return entry.view, nil
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, readRuntimeBudget)
	defer cancel()
	view, err := client.ReadRuntimeState(readCtx)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "site-config不可达")
	try.RejectIf(view.DataEpoch == "" || view.Phase == "" || view.Revision < 1, platform.CodeIntegrityError, false, "运行状态不完整")
	runtimeCache.Store(client, cacheEntry{view: view, readAt: time.Now()})
	return view, nil
}

// runtimeStatePath 是 site-config:readRuntimeState 的接口路径。
const runtimeStatePath = "/v1/runtime-state"

// maxRuntimeStateBytes 限制运行状态响应体，RuntimeState 远小于此值。
const maxRuntimeStateBytes = 1 << 20

// NewSiteConfigClient 构造各域共用的 site-config 运行状态客户端：以本服务
// 断言调用 GET /v1/runtime-state，并解开响应 {"state": RuntimeState} 外层；
// RuntimeState 的 dataEpoch/phase/restoreId/targetDataEpoch/maintenance 与
// RuntimeView 同名。
func NewSiteConfigClient(cfg platform.ServiceConfig, key platform.SigningKey) (platform.SiteConfigClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.Dependencies["site-config"]), "/")
	parsed, err := url.Parse(base)
	if base == "" || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "缺少site-config依赖地址")
	}
	return &siteConfigClient{
		endpoint: base + runtimeStatePath,
		http:     &http.Client{Transport: serviceauth.SigningTransport(cfg.Module, "site-config", key, nil)},
	}, nil
}

type siteConfigClient struct {
	endpoint string
	http     *http.Client
}

func (c *siteConfigClient) ReadRuntimeState(ctx context.Context) (_ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	// 调用链上的操作上下文可能带着早已过期的期限（长期循环沿用旧上下文）；运行状态读取自己给 10 秒。
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if op, ok := platform.OperationContextFrom(ctx); ok {
		deadline, _ := ctx.Deadline()
		op.Deadline = deadline.UTC().Format(time.RFC3339Nano)
		ctx = platform.WithOperationContext(ctx, op)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint, nil)
	try.RejectIf(err != nil, platform.CodeInternal, false, "运行状态请求构造失败")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "site-config不可达")
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRuntimeStateBytes))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取运行状态失败")
	if resp.StatusCode >= 300 {
		var problem platform.Problem
		_ = json.Unmarshal(raw, &problem)
		code := problem.Code
		if _, ok := platform.ProblemHTTPStatus[code]; !ok {
			code = platform.CodeDependencyUnavailable
		}
		return platform.RuntimeView{}, platform.NewError(code, problem.Retryable || code == platform.CodeDependencyUnavailable, "%s", problem.Detail)
	}
	var response struct {
		State platform.RuntimeView `json:"state"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil, platform.CodeDependencyUnavailable, true, "运行状态响应不合法")
	return response.State, nil
}

// OpenRuntime 在业务库打开前读取站点权威，并检查私有目录的维护状态。
func OpenRuntime(ctx context.Context, config platform.ServiceConfig, key platform.SigningKey) (_ platform.SiteConfigClient, _ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	client, err := NewSiteConfigClient(config, key)
	try.Check(err)
	view, err := ReadRuntime(ctx, client)
	try.Check(err)
	err = CheckDataRoot(config, view)
	try.Check(err)
	return client, view, nil
}

// SimpleAdmission 根据权威运行状态与已打开的数据代次决定是否接收业务。
func SimpleAdmission(runtime func(context.Context) (platform.RuntimeView, error), openedEpoch platform.Identifier) platform.WorkAdmission {
	a := NewAdmission("", runtime, openedEpoch)
	return func(ctx context.Context) (context.Context, func(), error) {
		if _, err := a.Runtime(ctx); err != nil {
			return nil, nil, err
		}
		return ctx, func() {}, nil
	}
}

// Runtime 统一核对站点状态与当前服务打开的数据代次。
func (a *Admission) Runtime(ctx context.Context) (_ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	view := try.Value(a.runtime(ctx))
	try.RejectIf(a.epoch != "" && view.DataEpoch != a.epoch, platform.CodeVersionMismatch, false, "进程数据代次已变化，等待重启")
	try.RejectIf(!view.Running(), platform.CodeLocked, true, "维护中不接受新业务")
	return view, nil
}

// CheckDataRoot 在打开业务库前拒绝旧版尚未完成的恢复和未解除的屏障。
// 已发布版本的控制记录只读，启动时不迁移或覆盖用户数据。
func CheckDataRoot(config platform.ServiceConfig, view platform.RuntimeView) (caught error) {
	defer try.Return(&caught)
	try.Check(ValidatePrivatePath(config.DataRoot, "directory", false))
	try.RejectIf(!view.Running(), platform.CodeLocked, false, "站点处于旧版维护状态，请先用原版本完成维护")
	path := filepath.Join(config.DataRoot, "control", "snapshot-barrier.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版维护记录不可读")
	}
	try.Check(ValidatePrivatePath(path, "regular-file", false))
	f, err := OpenFileNoFollow(path)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "旧版维护记录不可读")
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	var record struct {
		Input struct {
			BarrierID   string    `json:"barrierId"`
			OperationID string    `json:"operationId"`
			Mode        string    `json:"mode"`
			Deadline    time.Time `json:"deadline"`
		}
		Epoch     string
		InputHash string
		Status    struct{ Owner, State, BarrierID string }
	}
	try.RejectIf(err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &record) != nil, platform.CodeIntegrityError, false, "旧版维护记录损坏")
	payload, err := platform.CanonicalJSON(map[string]any{"Request": record.Input, "Epoch": record.Epoch})
	try.RejectIf(err != nil || record.Epoch == "" || record.InputHash != platform.HashBytes(payload) || record.Status.Owner != config.Module || record.Status.BarrierID != record.Input.BarrierID, platform.CodeIntegrityError, false, "旧版维护记录与服务不符")
	try.RejectIf(record.Status.State != "released", platform.CodeLocked, false, "旧版屏障尚未解除，请先用原版本完成维护")
	return nil
}

// Admission 将写窗口和待投递事件限制在当前服务已准入的工作范围内。
type Admission struct {
	owner   string
	runtime func(context.Context) (platform.RuntimeView, error)
	epoch   platform.Identifier
}

func NewAdmission(owner string, runtime func(context.Context) (platform.RuntimeView, error), epoch platform.Identifier) *Admission {
	return &Admission{owner: owner, runtime: runtime, epoch: epoch}
}

type workKey struct{ owner *Admission }

// 父工作结束后，即使子任务脱离请求取消信号也不能继续写入。
func (a *Admission) active(ctx context.Context) bool {
	work, ok := ctx.Value(workKey{a}).(context.Context)
	return ok && work.Err() == nil && ctx.Err() == nil
}

func (a *Admission) AdmitBusiness(ctx context.Context) (context.Context, func(), error) {
	if _, err := a.Runtime(ctx); err != nil {
		return nil, nil, err
	}
	work, cancel := context.WithCancel(ctx)
	return context.WithValue(work, workKey{a}, work), cancel, nil
}

func (a *Admission) WriteRuntime(ctx context.Context) (platform.RuntimeView, error) {
	if !a.active(ctx) {
		return platform.RuntimeView{}, platform.NewError(platform.CodeLocked, true, "写入没有有效执行窗口")
	}
	return a.Runtime(ctx)
}

func (a *Admission) BindOutboxEventScope(ctx context.Context, row platform.OutboxRow) (_ context.Context, _ func(), caught error) {
	defer try.Return(&caught)
	try.RejectIf(!a.active(ctx), platform.CodeLocked, false, "事件批次未准入或已结束")
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok || row.Producer != a.owner || row.DataEpoch != a.epoch || row.DataEpoch != op.DataEpoch || !platform.ValidIdentifier(row.EventID) || platform.HashBytes(row.Payload) != row.PayloadHash, platform.CodeIntegrityError, false, "原outbox事件绑定不符")
	op.OperationID, op.RootOperationID = row.EventID, row.EventID
	work, cancel := context.WithCancel(platform.WithOperationContext(ctx, op))
	return context.WithValue(work, workKey{a}, work), cancel, nil
}

// TaskGroup只监督已由域持久接受的本进程任务；费用与终态仍由域负责。
type TaskGroup struct {
	admit  platform.WorkAdmission
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	tasks  map[string]context.CancelFunc
	limit  int
	closed bool
	wg     sync.WaitGroup
	once   sync.Once
	done   chan struct{}
}

func NewTaskGroup(parent context.Context, maxConcurrent int, admit platform.WorkAdmission) (*TaskGroup, error) {
	if parent == nil || admit == nil || maxConcurrent < 1 || maxConcurrent > 256 {
		return nil, platform.NewError(platform.CodeValidation, false, "进程任务集合配置不合法")
	}
	ctx, cancel := context.WithCancel(parent)
	g := &TaskGroup{ctx: ctx, cancel: cancel, tasks: map[string]context.CancelFunc{}, limit: maxConcurrent, done: make(chan struct{}), admit: admit}
	context.AfterFunc(ctx, g.stop)
	return g, nil
}

// Start保留原截止及调用值，脱离HTTP断开；进程停止、Cancel仍取消下游IO。
func (g *TaskGroup) Start(ctx context.Context, key string, run func(context.Context) error) (bool, error) {
	deadline, ok := ctx.Deadline()
	if key == "" || run == nil || !ok || !deadline.After(time.Now()) {
		return false, platform.NewError(platform.CodeValidation, false, "任务缺少唯一key或有效原截止")
	}
	g.mu.Lock()
	if g.closed || g.ctx.Err() != nil {
		g.mu.Unlock()
		return false, platform.NewError(platform.CodeCancelled, false, "进程任务集合已关闭")
	}
	if _, exists := g.tasks[key]; exists {
		g.mu.Unlock()
		return false, nil
	}
	g.mu.Unlock()
	base, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	stop := context.AfterFunc(g.ctx, cancel)
	work, release, err := g.admit(base)
	if err != nil {
		cancel()
		stop()
		return false, err
	}
	accepted := false
	defer func() {
		if !accepted {
			cancel()
			stop()
			release()
		}
	}()
	g.mu.Lock()
	if g.closed || g.ctx.Err() != nil {
		g.mu.Unlock()
		return false, platform.NewError(platform.CodeCancelled, false, "进程任务集合已关闭")
	}
	if _, exists := g.tasks[key]; exists {
		g.mu.Unlock()
		return false, nil
	}
	if len(g.tasks) >= g.limit {
		g.mu.Unlock()
		return false, platform.NewError(platform.CodeRateLimited, true, "进程任务并发已满")
	}
	g.tasks[key] = cancel
	g.wg.Add(1)
	g.mu.Unlock()
	accepted = true
	go func() {
		defer func() {
			cancel()
			stop()
			g.mu.Lock()
			delete(g.tasks, key)
			g.mu.Unlock()
			release()
			g.wg.Done()
		}()
		_ = run(work)
	}()
	return true, nil
}

func (g *TaskGroup) Cancel(key string) bool {
	g.mu.Lock()
	cancel, ok := g.tasks[key]
	g.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}
func (g *TaskGroup) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-g.ctx.Done():
	}
	g.stop()
	<-g.done
	return nil
}
func (g *TaskGroup) Drain(ctx context.Context) error {
	g.stop()
	select {
	case <-g.done:
		return nil
	case <-ctx.Done():
		return platform.NormalizeIOError(ctx.Err(), platform.CodeDeadlineExceeded, false, "进程任务尚未全部退出")
	}
}
func (g *TaskGroup) stop() {
	g.once.Do(func() {
		g.mu.Lock()
		g.closed = true
		g.cancel()
		for _, cancel := range g.tasks {
			cancel()
		}
		g.mu.Unlock()
		go func() { g.wg.Wait(); close(g.done) }()
	})
}
