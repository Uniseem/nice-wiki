// Package httpservice 管理随上下文取消而关闭的单监听服务。
package httpservice

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/try"
)

type Server struct {
	server      *http.Server
	router      *apivalidate.PathRouter
	runtime     platform.SiteConfigClient
	epoch       platform.Identifier
	mounted     bool
	closers     []func()
	started     atomic.Bool
	active      atomic.Bool
	closed      atomic.Bool
	once        sync.Once
	shutdownErr error
}

func New(listen string, runtime platform.SiteConfigClient, epoch platform.Identifier, probes http.Handler) *Server {
	router := apivalidate.NewPathRouter(probes)
	return &Server{
		server: &http.Server{Addr: listen, Handler: router, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 64 << 10},
		router: router, runtime: runtime, epoch: epoch,
	}
}

// Mount 在存储恢复完成后挂载业务路径，保留独立的健康和就绪探针。
func (s *Server) Mount(handler http.Handler, paths map[string][]string, closer func()) {
	for path, methods := range paths {
		if path == "/healthz" || path == "/readyz" {
			continue
		}
		for _, method := range methods {
			s.router.Handle(method, path, handler)
		}
	}
	s.mounted = true
	s.closers = append(s.closers, closer)
}

func (s *Server) Active() bool { return s != nil && !s.closed.Load() && s.active.Load() }

// ReadyView 先核对本服务恢复状态，再读取站点权威并核对数据代次。
func (s *Server) ReadyView(ctx context.Context) (_ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!s.Active(), platform.CodeDependencyUnavailable, true, "服务循环不可用")
	try.RejectIf(!s.mounted, platform.CodeDependencyUnavailable, true, "本域恢复控制或journal尚未就绪")
	return ReadRuntime(ctx, s.runtime, s.epoch)
}

func (s *Server) Serve(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(s == nil || s.server == nil, platform.CodeValidation, false, "Application未装配")
	try.RejectIf(!s.started.CompareAndSwap(false, true), platform.CodeConflict, false, "同Application重复启动Serve")
	s.active.Store(true)
	defer s.active.Store(false)
	done := make(chan error, 1)
	go func() { done <- privatehttp.ListenAndServe(s.server) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return platform.NewError(platform.CodeInternal, false, "HTTP服务不可恢复错误")
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.Shutdown(shutdown)
	}
}

// Drain 等待在途请求结束，后台任务停止前不关闭存储。
func (s *Server) Drain(ctx context.Context) error {
	if err := s.server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "HTTP安全关闭未完成")
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.server == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	s.once.Do(func() {
		if err := s.server.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				s.shutdownErr = platform.NewError(platform.CodeDeadlineExceeded, true, "关闭期限内未能安全停止在途操作")
			} else {
				s.shutdownErr = platform.NewError(platform.CodeInternal, false, "关闭HTTP服务失败")
			}
			return
		}
		for _, closer := range s.closers {
			closer()
		}
		s.closed.Store(true)
	})
	return s.shutdownErr
}

// HealthStatus 对应公共探针合同。不同服务的 status 可以是状态码或状态名。
type HealthStatus struct {
	Capabilities []string `json:"capabilities"`
	Module       string   `json:"module"`
	Status       any      `json:"status"`
	Version      string   `json:"version"`
}

type ServiceReadiness struct {
	ActiveDataEpoch       *string           `json:"activeDataEpoch"`
	Health                HealthStatus      `json:"health"`
	Initialized           bool              `json:"initialized"`
	JournalRecovered      bool              `json:"journalRecovered"`
	Maintenance           bool              `json:"maintenance"`
	PublicRequestsAllowed bool              `json:"publicRequestsAllowed"`
	RuntimeRevision       platform.Revision `json:"runtimeRevision"`
	SafePoint             bool              `json:"safePoint"`
}

func Healthy(module string, status any, capabilities ...string) HealthStatus {
	if capabilities == nil {
		capabilities = []string{}
	}
	return HealthStatus{Module: module, Version: "1", Status: status, Capabilities: capabilities}
}

// Readiness 用于已完成日志恢复的服务。额外的放行条件、运行版本和安全点由各域填写。
func (h HealthStatus) Readiness(view platform.RuntimeView, epoch *string, initialized bool) ServiceReadiness {
	return ServiceReadiness{
		Health: h, ActiveDataEpoch: epoch, Initialized: initialized,
		Maintenance: view.Maintenance, PublicRequestsAllowed: !view.Maintenance && view.Phase == platform.PhaseRunning,
		JournalRecovered: true, SafePoint: true,
	}
}

func ActiveEpoch(epoch string) *string {
	if epoch == "" {
		return nil
	}
	return &epoch
}

func ReadRuntime(ctx context.Context, runtime platform.SiteConfigClient, epoch string) (_ platform.RuntimeView, caught error) {
	defer try.Return(&caught)
	view := try.Value(lifecycle.ReadRuntime(ctx, runtime))
	try.RejectIf(epoch != "" && view.DataEpoch != epoch, platform.CodeDependencyUnavailable, true, "数据代次已变化，等待重启换入")
	return view, nil
}
