package httpservice

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/privatehttp"
)

const (
	ready int32 = iota
	draining
	closed
)

// Host 管理单个内部监听器。停止接收请求和关闭领域资源是两个独立的阶段。
type Host struct {
	*http.Server
	state            atomic.Int32
	started, serving atomic.Bool
	drainOnce        sync.Once
	drainErr         error
	closeOnce        sync.Once
	closeErr         error
}

func NewHost(addr string, handler http.Handler) *Host {
	return &Host{Server: &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 64 << 10}}
}

func (h *Host) Ready() bool  { return h != nil && h.state.Load() == ready }
func (h *Host) Closed() bool { return h == nil || h.state.Load() == closed }
func (h *Host) Active() bool { return !h.Closed() && h.serving.Load() }

func (h *Host) begin() error {
	if !h.started.CompareAndSwap(false, true) {
		return platform.NewError(platform.CodeConflict, false, "同Application重复启动Serve")
	}
	h.serving.Store(true)
	return nil
}

func (h *Host) listen() error {
	if err := privatehttp.ListenAndServe(h.Server); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return platform.NewError(platform.CodeInternal, false, "HTTP服务不可恢复错误")
	}
	return nil
}

// Listen 由进程模板在服务退出时统一触发关闭。
func (h *Host) Listen() error {
	if err := h.begin(); err != nil {
		return err
	}
	defer h.serving.Store(false)
	return h.listen()
}

// ListenUntil 在请求取消时触发关闭，返回监听器本身的运行结果。
func (h *Host) ListenUntil(ctx context.Context, start func(), shutdown func(context.Context) error) error {
	if err := h.begin(); err != nil {
		return err
	}
	defer h.serving.Store(false)
	if start != nil {
		start()
	}
	stop := context.AfterFunc(ctx, func() {
		work, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = shutdown(work)
	})
	defer stop()
	return h.listen()
}

// Run 取消时等待关闭回调，并把关闭错误交给调用方。
func (h *Host) Run(ctx context.Context, shutdown func(context.Context) error) error {
	if err := h.begin(); err != nil {
		return err
	}
	defer h.serving.Store(false)
	done := make(chan error, 1)
	go func() { done <- h.listen() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		work, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return shutdown(work)
	}
}

func (h *Host) BeginDrain() { h.state.CompareAndSwap(ready, draining) }

func (h *Host) StopHTTP(ctx context.Context) error {
	h.BeginDrain()
	return h.Server.Shutdown(ctx)
}

// DrainOnce 供需要单独排空在途请求的服务使用。并发调用共享第一次排空的结果。
func (h *Host) DrainOnce(ctx context.Context, deadline, other string) error {
	h.drainOnce.Do(func() {
		h.drainErr = shutdownError(h.StopHTTP(ctx), deadline, other)
	})
	return h.drainErr
}

func shutdownError(err error, deadline, other string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return platform.NewError(platform.CodeDeadlineExceeded, true, "%s", deadline)
	}
	return platform.NewError(platform.CodeInternal, false, "%s", other)
}

// CloseOnce 仅在本域停止所有资源之后标记为已关闭，失败时保留原错误。
func (h *Host) CloseOnce(close func() error) error {
	h.closeOnce.Do(func() {
		h.closeErr = close()
		if h.closeErr == nil {
			h.state.Store(closed)
		}
	})
	return h.closeErr
}

func (h *Host) Stop(ctx context.Context, finish func() error) error {
	return h.CloseOnce(func() error {
		if err := h.StopHTTP(ctx); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				err = ctx.Err()
			}
			return shutdownError(err, "关闭期限内未能安全停止在途操作", "关闭HTTP服务失败")
		}
		if finish != nil {
			return finish()
		}
		return nil
	})
}
