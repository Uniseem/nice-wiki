package platform

import (
	"context"
	"sync"
	"sync/atomic"
)

// RunParallel 按档位并发处理独立批次。回调收到稳定下标，调用方按下标合并结果。
func RunParallel(ctx context.Context, count, limit int, run func(context.Context, int) error) error {
	if count == 0 {
		return nil
	}
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int64
	var group sync.WaitGroup
	for range min(count, max(1, limit)) {
		group.Go(func() {
			for work.Err() == nil {
				index := int(next.Add(1)) - 1
				if index >= count {
					return
				}
				if err := run(work, index); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	group.Wait()
	return context.Cause(work)
}
