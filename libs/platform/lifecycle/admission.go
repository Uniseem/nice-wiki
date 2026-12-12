package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"nice-wiki/libs/platform"
)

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
func (a *Admission) Runtime(ctx context.Context) (platform.RuntimeView, error) {
	view, err := a.runtime(ctx)
	if err != nil {
		return platform.RuntimeView{}, err
	}
	if a.epoch != "" && view.DataEpoch != a.epoch {
		return platform.RuntimeView{}, platform.NewError(platform.CodeVersionMismatch, false, "进程数据代次已变化，等待重启")
	}
	if !view.Running() {
		return platform.RuntimeView{}, platform.NewError(platform.CodeLocked, true, "维护中不接受新业务")
	}
	return view, nil
}

// CheckDataRoot 在打开业务库前拒绝旧版尚未完成的恢复和未解除的屏障。
// 已发布版本的控制记录只读，启动时不迁移或覆盖用户数据。
func CheckDataRoot(config platform.ServiceConfig, view platform.RuntimeView) error {
	if err := ValidatePrivatePath(config.DataRoot, "directory", false); err != nil {
		return err
	}
	if !view.Running() {
		return platform.NewError(platform.CodeLocked, false, "站点处于旧版维护状态，请先用原版本完成维护")
	}
	path := filepath.Join(config.DataRoot, "control", "snapshot-barrier.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版维护记录不可读")
	}
	if err := ValidatePrivatePath(path, "regular-file", false); err != nil {
		return err
	}
	f, err := OpenFileNoFollow(path)
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版维护记录不可读")
	}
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
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &record) != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版维护记录损坏")
	}
	payload, err := platform.CanonicalJSON(map[string]any{"Request": record.Input, "Epoch": record.Epoch})
	if err != nil || record.Epoch == "" || record.InputHash != platform.HashBytes(payload) || record.Status.Owner != config.Module || record.Status.BarrierID != record.Input.BarrierID {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版维护记录与服务不符")
	}
	if record.Status.State != "released" {
		return platform.NewError(platform.CodeLocked, false, "旧版屏障尚未解除，请先用原版本完成维护")
	}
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

func (a *Admission) BindOutboxEventScope(ctx context.Context, row platform.OutboxRow) (context.Context, func(), error) {
	if !a.active(ctx) {
		return nil, nil, platform.NewError(platform.CodeLocked, false, "事件批次未准入或已结束")
	}
	op, ok := platform.OperationContextFrom(ctx)
	if !ok || row.Producer != a.owner || row.DataEpoch != a.epoch || row.DataEpoch != op.DataEpoch || !platform.ValidIdentifier(row.EventID) || platform.HashBytes(row.Payload) != row.PayloadHash {
		return nil, nil, platform.NewError(platform.CodeIntegrityError, false, "原outbox事件绑定不符")
	}
	op.OperationID, op.RootOperationID = row.EventID, row.EventID
	work, cancel := context.WithCancel(platform.WithOperationContext(ctx, op))
	return context.WithValue(work, workKey{a}, work), cancel, nil
}
