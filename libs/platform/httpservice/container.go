package httpservice

import (
	"context"
	"net/http"

	"nice-wiki/libs/platform"
)

// Container 统一管理内部服务的监听、后台任务和资源关闭。
// 业务模块只登记自己的处理函数、探针与关闭回调。
type Container struct {
	Host    *Host
	tasks   []platform.BackgroundTask
	closers []func(context.Context) error
}

func (c *Container) init(addr string, handler http.Handler) *Container {
	if c == nil {
		c = &Container{}
	}
	c.Host = NewHost(addr, handler)
	return c
}

func NewContainer(listen string, handler http.Handler) *Container {
	return (&Container{}).init(listen, handler)
}

func (c *Container) Serve(ctx context.Context) error {
	if c == nil || c.Host == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return c.Host.Run(ctx, c.Shutdown)
}

func (c *Container) Shutdown(ctx context.Context) error {
	if c == nil || c.Host == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return c.Host.Stop(ctx, func() error {
		for i := len(c.closers) - 1; i >= 0; i-- {
			if err := c.closers[i](ctx); err != nil {
				return err
			}
		}
		return nil
	})
}

// Drain 只停止接收新请求，私有存储由后台任务退出后的 Shutdown 关闭。
func (c *Container) Drain(ctx context.Context) error {
	if c == nil || c.Host == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return c.Host.DrainOnce(ctx, "关闭期限内未能安全停止在途操作", "停止HTTP入口失败")
}

func (c *Container) SetBackgroundTasks(tasks []platform.BackgroundTask) {
	c.tasks = append([]platform.BackgroundTask(nil), tasks...)
}

func (c *Container) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask(nil), c.tasks...)
}

func (c *Container) OnShutdown(close func(context.Context) error) {
	if close != nil {
		c.closers = append(c.closers, close)
	}
}

func (c *Container) OnClose(close func() error) {
	c.OnShutdown(func(context.Context) error { return close() })
}
