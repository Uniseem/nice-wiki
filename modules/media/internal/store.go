package media

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
)

// mediaStore 只用于仍存在的上传、引用和事件后台，不提供管理清理入口。
func mediaStore(op platform.OperationContext) (_ *localBlobStore, caught error) {
	defer try.Return(&caught)
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体私有存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "媒体操作不属于已打开数据代次")
	return s, nil
}

// InstallJobsClient 装配本域事件与outbox共用的jobs客户端。
func InstallJobsClient(client *serviceclient.JobsClient) error {
	s, ok := currentBlobStore().(*localBlobStore)
	if !ok || client == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "媒体后台客户端未装配")
	}
	s.jobs = client
	return nil
}
