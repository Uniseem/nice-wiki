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
func (s *Server) ReadyView(ctx context.Context) (platform.RuntimeView, error) {
	if !s.Active() {
		return platform.RuntimeView{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务循环不可用")
	}
	if !s.mounted {
		return platform.RuntimeView{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本域恢复控制或journal尚未就绪")
	}
	view, err := lifecycle.ReadRuntime(ctx, s.runtime)
	if err != nil {
		return platform.RuntimeView{}, err
	}
	if s.epoch != "" && view.DataEpoch != s.epoch {
		return platform.RuntimeView{}, platform.NewError(platform.CodeDependencyUnavailable, true, "数据代次已变化，等待重启换入")
	}
	return view, nil
}

func (s *Server) Serve(ctx context.Context) error {
	if s == nil || s.server == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	if !s.started.CompareAndSwap(false, true) {
		return platform.NewError(platform.CodeConflict, false, "同Application重复启动Serve")
	}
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
