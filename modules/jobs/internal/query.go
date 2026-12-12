package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

type ReadJobInput struct {
	JobID     platform.Identifier
	Actor     platform.AuthContext
	DataEpoch platform.Identifier
}

type ReadJobResult = gen.ReadJobResult

// ReadJob 在最新功能授权下读取同一代次的安全状态及已有结果引用。
func ReadJob(ctx context.Context, op OperationContext, in ReadJobInput) (_ ReadJobResult, caught error) {
	defer try.Return(&caught)
	authorized, err := authorizeJobRead(ctx, op, in.JobID)
	try.Check(err)
	work, err := beginLeaseOperation(ctx, op, in.DataEpoch)
	try.Check(err)
	defer work.close()
	job, err := work.readJobRecord(ctx, in.JobID, in.DataEpoch)
	try.Check(err)
	try.RejectIf(job.owner != authorized.owner || job.jobType != authorized.jobType || job.epoch != authorized.epoch, platform.CodeConflict, false, "任务授权作用域已变化")
	result := ReadJobResult{State: job.state, Revision: int(job.revision), ResultRefs: []string{}}
	var primary string
	var refs []byte
	err = work.tx.QueryRowContext(ctx, `SELECT result_ref,paid_result_refs_json FROM job_results WHERE job_id=?`, in.JobID).Scan(&primary, &refs)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	try.Map(err, mapQueueDBError)
	try.RejectIf(json.Unmarshal(refs, &result.ResultRefs) != nil, platform.CodeIntegrityError, false, "任务付费结果引用损坏")
	if primary != "" {
		var ref ObjectRef
		try.RejectIf(json.Unmarshal([]byte(primary), &ref) != nil, platform.CodeIntegrityError, false, "任务结果引用损坏")
		result.ResultRefs = append(result.ResultRefs, ref.ObjectId)
	}
	return result, nil
}

func authorizeJobManagement(ctx context.Context, op OperationContext, jobID string) (_ jobRecord, caught error) {
	defer try.Return(&caught)
	store := currentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	store.mu.RLock()
	if store.closed || store.identity == nil {
		store.mu.RUnlock()
		return jobRecord{}, platform.NewError(platform.CodeDependencyUnavailable, true, "任务管理授权尚未装配")
	}
	job := jobRecord{id: jobID}
	err := store.db.QueryRowContext(ctx, `SELECT owner,type,data_epoch FROM jobs WHERE job_id=?`, jobID).Scan(&job.owner, &job.jobType, &job.epoch)
	client := store.identity
	store.mu.RUnlock()
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "任务不存在")
	try.Map(err, mapQueueDBError)
	if job.epoch != op.DataEpoch {
		return jobRecord{}, epochMismatch()
	}
	// 任务所属服务管理自己的任务（问答取消访客停掉的一轮、知识索引取消被替换的建索引任务等）不需要管理员权限；
	// 传输层只放这些服务调用 cancelJob。
	if op.Actor.Kind == "service" && op.Actor.SubjectID == op.CallerService && op.CallerService == job.owner {
		return job, nil
	}
	permission, err := jobManagementPermission(job.owner, job.jobType)
	try.Check(err)
	try.Check(authorizePermission(ctx, op, client, permission, jobID))
	return job, nil
}

func authorizePermission(ctx context.Context, op OperationContext, client *gen.IdentityClient, permission string, resourceID string) (caught error) {
	defer try.Return(&caught)
	var sessionID *string
	if op.Actor.SessionID != "" {
		sessionID = &op.Actor.SessionID
	}
	body := struct {
		SubjectID                  string  `json:"subjectId"`
		SessionID                  *string `json:"sessionId"`
		SiteID                     string  `json:"siteId"`
		Permission                 string  `json:"permission"`
		ResourceID                 string  `json:"resourceId"`
		ExpectedPermissionRevision *int64  `json:"expectedPermissionRevision"`
	}{op.Actor.SubjectID, sessionID, op.Actor.SiteID, permission, resourceID, nil}
	raw := try.Value(client.CheckAuthorization(platform.WithOperationContext(ctx, op), body))
	var decision struct {
		Authorized *bool `json:"authorized"`
	}
	if err := json.Unmarshal(raw, &decision); err != nil || decision.Authorized == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "任务管理授权响应不可用")
	}
	try.RejectIf(!*decision.Authorized, platform.CodeForbidden, false, "没有该任务所属功能的管理权限")
	return nil
}

// jobManagementPermission只用持久owner/type配对，不信任用户筛选作授权来源。
func jobManagementPermission(owner string, jobType string) (string, error) {
	for _, entry := range gen.JobTypes {
		if entry.Owner == owner && entry.Type == jobType && entry.ManagementPermission != "" {
			return entry.ManagementPermission, nil
		}
	}
	return "", platform.NewError(platform.CodeIntegrityError, false, "任务类型缺少具体管理权限")
}

// authorizeJobRead 的纯服务路径只开放持久owner本人，不扩展管理功能。
func authorizeJobRead(ctx context.Context, op OperationContext, jobID string) (_ jobRecord, caught error) {
	defer try.Return(&caught)
	if op.Actor.Kind != "service" {
		return authorizeJobManagement(ctx, op, jobID)
	}
	store := currentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	store.mu.RLock()
	if store.closed || store.siteID == nil {
		store.mu.RUnlock()
		return jobRecord{}, platform.NewError(platform.CodeDependencyUnavailable, true, "任务真实站点身份尚未装配")
	}
	db, siteProvider := store.db, store.siteID
	store.mu.RUnlock()
	siteID, err := siteProvider(ctx, op.DataEpoch)
	try.Check(err)
	try.RejectIf(siteID == "" || op.Actor.SubjectID != op.CallerService || op.Actor.SiteID != siteID, platform.CodeForbidden, false, "任务读取身份不属于当前站点")
	job := jobRecord{id: jobID}
	err = db.QueryRowContext(ctx, `SELECT owner,type,data_epoch FROM jobs WHERE job_id=?`, jobID).Scan(&job.owner, &job.jobType, &job.epoch)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "任务不存在")
	try.Map(err, mapQueueDBError)
	try.RejectIf(job.owner != op.CallerService, platform.CodeForbidden, false, "只能读取本服务所属任务")
	if job.epoch != op.DataEpoch {
		return jobRecord{}, epochMismatch()
	}
	_, err = jobManagementPermission(job.owner, job.jobType)
	try.Check(err)
	return job, nil
}
