// Package internal 提供 jobs 域内部的任务校验与状态规则。
package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"mime"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

type ManagementPageRequest struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}
type ManagementPageInfo struct {
	HasMore    bool   `json:"hasMore"`
	NextCursor string `json:"nextCursor,omitempty"`
}
type JobProgressSummary struct {
	Seq            int64  `json:"seq"`
	Phase          string `json:"phase"`
	CompletedUnits int64  `json:"completedUnits"`
	TotalUnits     int64  `json:"totalUnits"`
}
type JobSummary struct {
	Trigger         string              `json:"trigger,omitempty"`
	TargetLanguage  string              `json:"targetLanguage,omitempty"`
	CreatedAt       string              `json:"createdAt,omitempty"`
	JobID           string              `json:"jobId"`
	OperationID     string              `json:"operationId"`
	RootOperationID *string             `json:"rootOperationId"`
	Owner           string              `json:"owner"`
	Type            string              `json:"type"`
	State           string              `json:"state"`
	Revision        int64               `json:"revision"`
	Attempt         int64               `json:"attempt"`
	LastErrorCode   string              `json:"lastErrorCode"`
	Progress        *JobProgressSummary `json:"progress,omitempty"`
}
type ListJobsInput struct {
	Page  ManagementPageRequest `json:"page"`
	State string                `json:"state"`
	Owner string                `json:"owner,omitempty"`
}
type ListJobsResult struct {
	Items    []JobSummary       `json:"items"`
	PageInfo ManagementPageInfo `json:"pageInfo"`
}
type DeliverySummary struct {
	DeliveryID    string `json:"deliveryId"`
	EventType     string `json:"eventType"`
	EventVersion  int    `json:"eventVersion"`
	Producer      string `json:"producer"`
	Consumer      string `json:"consumer"`
	Attempts      int64  `json:"attempts"`
	LastErrorCode string `json:"lastErrorCode"`
}
type ListDeliveriesInput struct {
	Page     ManagementPageRequest `json:"page"`
	Producer string                `json:"producer,omitempty"`
}
type ListDeliveriesResult struct {
	Items    []DeliverySummary  `json:"items"`
	PageInfo ManagementPageInfo `json:"pageInfo"`
}
type RetryJobInput struct {
	JobID string `json:"jobId"`
}
type RetryJobResult struct {
	Job JobSummary `json:"job"`
}

type managementCursor struct {
	ID string `json:"id"`
}
type managementKeyContext struct{}
type managementItem struct {
	id         string
	permission string
	job        JobSummary
	delivery   DeliverySummary
}
type retryCandidate struct {
	job     jobRecord
	request OwnerRecoveryRequest
	checker OwnerRecoveryChecker
}

// WithManagementKey 只注入可信启动配置；游标签名与验签均复用平台。
func WithManagementKey(ctx context.Context, key platform.SigningKey) context.Context {
	return context.WithValue(ctx, managementKeyContext{}, key)
}

// ListJobs 先逐资源核当前业务权限，再从有权条目计算分页。
func ListJobs(ctx context.Context, op OperationContext, input ListJobsInput) (_ ListJobsResult, caught error) {
	defer try.Return(&caught)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	if input.State == "" {
		input.State = "active"
	}
	filters, _ := json.Marshal(struct {
		Owner, State string
		Limit        int
	}{input.Owner, input.State, input.Page.Limit})
	position, scope := try.Pair(managementPage(ctx, op, "jobs", string(filters), input.Page))
	items := []managementItem{}
	for len(items) <= input.Page.Limit {
		batch := try.Value(listJobBatch(ctx, op, input, position.ID))
		if len(batch) == 0 {
			break
		}
		position.ID = batch[len(batch)-1].id
		allowed := try.Value(filterManagementBatch(ctx, op, batch, input.Page.Limit+1-len(items)))
		items = append(items, allowed...)
		if len(batch) < 100 {
			break
		}
	}
	page := try.Value(finishManagementPage(ctx, scope, items, input.Page.Limit))
	if len(items) > input.Page.Limit {
		items = items[:input.Page.Limit]
	}
	result := ListJobsResult{Items: make([]JobSummary, 0, len(items)), PageInfo: page}
	for _, item := range items {
		result.Items = append(result.Items, item.job)
	}
	return result, nil
}

// ListDeliveries 只暴露经过生产方具体管理权限过滤的死信元数据。
func ListDeliveries(ctx context.Context, op OperationContext, input ListDeliveriesInput) (_ ListDeliveriesResult, caught error) {
	defer try.Return(&caught)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	filters, _ := json.Marshal(struct {
		Producer string
		Limit    int
	}{input.Producer, input.Page.Limit})
	position, scope := try.Pair(managementPage(ctx, op, "deliveries", string(filters), input.Page))
	items := []managementItem{}
	for len(items) <= input.Page.Limit {
		batch := try.Value(listDeliveryBatch(ctx, op, input, position.ID))
		if len(batch) == 0 {
			break
		}
		position.ID = batch[len(batch)-1].id
		allowed := try.Value(filterManagementBatch(ctx, op, batch, input.Page.Limit+1-len(items)))
		items = append(items, allowed...)
		if len(batch) < 100 {
			break
		}
	}
	page := try.Value(finishManagementPage(ctx, scope, items, input.Page.Limit))
	if len(items) > input.Page.Limit {
		items = items[:input.Page.Limit]
	}
	result := ListDeliveriesResult{Items: make([]DeliverySummary, 0, len(items)), PageInfo: page}
	for _, item := range items {
		result.Items = append(result.Items, item.delivery)
	}
	return result, nil
}

func managementPage(ctx context.Context, op OperationContext, kind string, filters string, page ManagementPageRequest) (_ managementCursor, _ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin", platform.CodeForbidden, false, "管理列表仅接受当前后台主体")
	key, ok := ctx.Value(managementKeyContext{}).(platform.SigningKey)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "管理游标签名器尚未装配")
	binding, _ := json.Marshal(struct {
		Kind, Filters, Caller, Epoch, Subject, Site, Session string
		SessionRevision, PermissionRevision                  int64
	}{kind, filters, op.CallerService, op.DataEpoch, op.Actor.SubjectID, op.Actor.SiteID, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision})
	scope := "jobs.management.v1:" + platform.HashBytes(binding)
	position := managementCursor{}
	if page.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(key, scope, page.Cursor))
		try.RejectIf(json.Unmarshal(raw, &position) != nil || position.ID == "", platform.CodeValidation, false, "管理游标载荷不可用")
	}
	return position, scope, nil
}

func finishManagementPage(ctx context.Context, scope string, items []managementItem, limit int) (ManagementPageInfo, error) {
	page := ManagementPageInfo{HasMore: len(items) > limit}
	if !page.HasMore {
		return page, nil
	}
	key, _ := ctx.Value(managementKeyContext{}).(platform.SigningKey)
	raw, _ := json.Marshal(managementCursor{ID: items[limit-1].id})
	cursor, err := serviceauth.SignCursor(key, scope, raw)
	if err != nil {
		return ManagementPageInfo{}, err
	}
	page.NextCursor = cursor
	return page, nil
}

func listJobBatch(ctx context.Context, op OperationContext, input ListJobsInput, after string) (_ []managementItem, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	rows, err := work.tx.QueryContext(ctx, `SELECT job_id FROM jobs WHERE data_epoch=? AND (?='' OR (created_at,job_id)<((SELECT created_at FROM jobs WHERE job_id=? AND data_epoch=?),?)) AND (?='' OR owner=?)
        AND (?='all' OR state=? OR (?='active' AND state IN ('queued','leased','running','retry-wait','cancel-requested','orphan')) OR (?='failed' AND state IN ('retry-wait','dead-letter','orphan')))
        ORDER BY created_at DESC,job_id DESC LIMIT 100`, op.DataEpoch, after, after, op.DataEpoch, after, input.Owner, input.Owner, input.State, input.State, input.State, input.State)
	try.Map(err, mapQueueDBError)
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, mapQueueDBError(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	try.Map(err, mapQueueDBError)
	items := make([]managementItem, 0, len(ids))
	for _, id := range ids {
		summary := try.Value(readJobSummary(ctx, work, id))
		permission := try.Value(jobManagementPermission(summary.Owner, summary.Type))
		items = append(items, managementItem{id: id, permission: permission, job: summary})
	}
	return items, nil
}

func listDeliveryBatch(ctx context.Context, op OperationContext, input ListDeliveriesInput, after string) (_ []managementItem, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	rows, err := work.tx.QueryContext(ctx, `SELECT d.delivery_id,e.event_type,e.event_version,e.producer,d.consumer_id,d.attempt,d.last_error_code
        FROM deliveries d JOIN events e ON e.event_id=d.event_id WHERE e.data_epoch=? AND d.state='dead-letter'
        AND d.delivery_id>? AND (?='' OR e.producer=?) ORDER BY d.delivery_id LIMIT 100`, op.DataEpoch, after, input.Producer, input.Producer)
	try.Map(err, mapQueueDBError)
	defer rows.Close()
	items := []managementItem{}
	for rows.Next() {
		var summary DeliverySummary
		try.Map(rows.Scan(&summary.DeliveryID, &summary.EventType, &summary.EventVersion, &summary.Producer, &summary.Consumer, &summary.Attempts, &summary.LastErrorCode), mapQueueDBError)
		definition, err := findEventDefinition(summary.EventType, summary.EventVersion)
		try.RejectIf(err != nil || definition.Producer != summary.Producer || definition.ManagementPermission == "", platform.CodeIntegrityError, false, "死信生产方或版本目录不一致")
		items = append(items, managementItem{id: summary.DeliveryID, permission: definition.ManagementPermission, delivery: summary})
	}
	try.Map(rows.Err(), mapQueueDBError)
	return items, nil
}

func filterManagementBatch(ctx context.Context, op OperationContext, batch []managementItem, needed int) (_ []managementItem, caught error) {
	defer try.Return(&caught)
	store := currentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "管理存储尚未装配")
	store.mu.RLock()
	client := store.identity
	closed := store.closed
	store.mu.RUnlock()
	try.RejectIf(closed || client == nil, platform.CodeDependencyUnavailable, true, "当前业务授权尚未装配")
	items := []managementItem{}
	for _, item := range batch {
		if err := authorizePermission(ctx, op, client, item.permission, item.id); err != nil {
			var failure *platform.Error
			if errors.As(err, &failure) && failure.Code == platform.CodeForbidden {
				continue
			}
			return nil, err
		}
		items = append(items, item)
		if len(items) == needed {
			break
		}
	}
	return items, nil
}

func readJobSummary(ctx context.Context, work *leaseOperation, jobID string) (JobSummary, error) {
	var result JobSummary
	var root string
	err := work.tx.QueryRowContext(ctx, `SELECT job_id,operation_id,root_operation_id,owner,type,state,revision,attempt,last_error_code,trigger_event,target_language,created_at
        FROM jobs WHERE job_id=? AND data_epoch=?`, jobID, work.runtime.DataEpoch).Scan(&result.JobID, &result.OperationID, &root, &result.Owner, &result.Type, &result.State, &result.Revision, &result.Attempt, &result.LastErrorCode, &result.Trigger, &result.TargetLanguage, &result.CreatedAt)
	if err != nil {
		return JobSummary{}, mapQueueDBError(err)
	}
	if root != "" {
		result.RootOperationID = &root
	}
	var progress JobProgressSummary
	err = work.tx.QueryRowContext(ctx, `SELECT seq,phase,completed_units,total_units FROM progress WHERE job_id=? ORDER BY seq DESC LIMIT 1`, jobID).Scan(&progress.Seq, &progress.Phase, &progress.CompletedUnits, &progress.TotalUnits)
	if err == nil {
		result.Progress = &progress
	} else if !errors.Is(err, sql.ErrNoRows) {
		return JobSummary{}, mapQueueDBError(err)
	}
	return result, nil
}

// RetryJob 先回原回执；只有owner证明无未决费用时才沿原付费根重排。
func RetryJob(ctx context.Context, op OperationContext, input RetryJobInput) (_ RetryJobResult, caught error) {
	defer try.Return(&caught)
	authorized := try.Value(authorizeJobManagement(ctx, op, input.JobID))
	candidate, prior := try.Pair(inspectManualRetry(ctx, op, input, authorized))
	if prior != nil {
		return *prior, nil
	}
	recovery := try.Value(candidate.checker(ctx, op, candidate.request))
	try.RejectIf(recovery.Status != "completed" && recovery.Status != "safeToRetry", platform.CodeDependencyUnavailable, true, "owner尚未确认任务结果或费用安全")
	try.RejectIf(recovery.Status == "safeToRetry" && candidate.request.RootOperationID == "", platform.CodeConflict, false, "历史任务付费根未知，不能人工重排")
	return applyManualRetry(ctx, op, input, candidate, recovery)
}

func inspectManualRetry(ctx context.Context, op OperationContext, input RetryJobInput, authorized jobRecord) (_ retryCandidate, _ *RetryJobResult, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, input.JobID, op.DataEpoch))
	try.RejectIf(job.owner != authorized.owner || job.jobType != authorized.jobType || job.epoch != authorized.epoch, platform.CodeConflict, false, "任务授权作用域已变化")
	prior, err := readRetryReceipt(ctx, op, work, input)
	if err != nil || prior != nil {
		return retryCandidate{}, prior, err
	}
	try.RejectIf(job.state != "dead-letter" || job.cancelRequested, platform.CodeConflict, false, "只能人工处理未取消的失败终局")
	request := OwnerRecoveryRequest{JobID: job.id, Owner: job.owner, Type: job.jobType, DataEpoch: job.epoch, ExpiredFence: job.fence, Attempt: job.attempt}
	var encoded []byte
	try.Map(work.tx.QueryRowContext(ctx, `SELECT immutable_input_ref,root_operation_id FROM jobs WHERE job_id=?`, job.id).Scan(&encoded, &request.RootOperationID), mapQueueDBError)
	try.RejectIf(json.Unmarshal(encoded, &request.InputRef) != nil || request.InputRef.Owner != job.owner, platform.CodeIntegrityError, false, "原任务输入引用不可用")
	var leaseCount int
	try.Map(work.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM leases WHERE job_id=?`, job.id).Scan(&leaseCount), mapQueueDBError)
	try.RejectIf(leaseCount != 0, platform.CodeIntegrityError, false, "失败终局仍有执行租约")
	try.RejectIf(work.store.recovery == nil, platform.CodeDependencyUnavailable, true, "owner持久恢复确认尚未装配")
	return retryCandidate{job: job, request: request, checker: work.store.recovery}, nil, nil
}

func applyManualRetry(ctx context.Context, op OperationContext, input RetryJobInput, candidate retryCandidate, recovery OwnerRecoveryResult) (_ RetryJobResult, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, input.JobID, op.DataEpoch))
	try.RejectIf(job.owner != candidate.job.owner || job.jobType != candidate.job.jobType || job.epoch != candidate.job.epoch, platform.CodeConflict, false, "任务授权作用域已变化")
	prior := try.Value(readRetryReceipt(ctx, op, work, input))
	if prior != nil {
		return *prior, nil
	}
	try.RejectIf(job.state != "dead-letter" || job.cancelRequested || job.revision != candidate.job.revision || job.fence != candidate.job.fence, platform.CodeConflict, false, "owner确认期间任务状态已变化")
	try.Check(preserveRetryResults(ctx, work, job, recovery))
	state := "queued"
	attempt := int64(0)
	if recovery.Status == "completed" {
		state, attempt = "succeeded", job.attempt
	}
	updated, err := work.tx.ExecContext(ctx, `UPDATE jobs SET state=?,attempt=?,fencing_counter=fencing_counter+1,revision=revision+1,last_error_code='',not_before=?,updated_at=?
        WHERE job_id=? AND data_epoch=? AND state='dead-letter' AND cancel_requested=0 AND revision=? AND fencing_counter=?`,
		state, attempt, work.now.Format(time.RFC3339Nano), work.now.Format(time.RFC3339Nano), job.id, job.epoch, job.revision, job.fence)
	try.Map(err, mapQueueDBError)
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return RetryJobResult{}, platform.NewError(platform.CodeConflict, false, "失败终局已被其他操作处理")
	}
	try.Check(work.enqueueState(job.id, job.owner, job.epoch, state, job.revision+1))
	summary, err := readJobSummary(ctx, work, job.id)
	try.Check(err)
	result := RetryJobResult{Job: summary}
	encoded, _ := json.Marshal(result)
	if _, err := work.tx.ExecContext(ctx, `INSERT INTO job_management_operations(caller,data_epoch,operation_id,request_hash,result_json,created_at) VALUES(?,?,?,?,?,?)`,
		op.CallerService, op.DataEpoch, op.OperationID, retryRequestHash(input, op.Actor.SubjectID, op.Actor.SiteID), encoded, work.now.Format(time.RFC3339Nano)); err != nil {
		return RetryJobResult{}, mapQueueDBError(err)
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

func readRetryReceipt(ctx context.Context, op OperationContext, work *leaseOperation, input RetryJobInput) (_ *RetryJobResult, caught error) {
	defer try.Return(&caught)
	var hash string
	var encoded []byte
	err := work.tx.QueryRowContext(ctx, `SELECT request_hash,result_json FROM job_management_operations WHERE caller=? AND data_epoch=? AND operation_id=?`, op.CallerService, op.DataEpoch, op.OperationID).Scan(&hash, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	try.Map(err, mapQueueDBError)
	try.RejectIf(hash != retryRequestHash(input, op.Actor.SubjectID, op.Actor.SiteID), platform.CodeConflict, false, "人工操作键已绑定其他输入或主体")
	var result RetryJobResult
	try.RejectIf(json.Unmarshal(encoded, &result) != nil, platform.CodeIntegrityError, false, "人工任务操作回执损坏")
	return &result, nil
}

func retryRequestHash(input RetryJobInput, subjectID string, siteID string) string {
	encoded, _ := json.Marshal(struct{ JobID, SubjectID, SiteID string }{input.JobID, subjectID, siteID})
	return platform.HashBytes(encoded)
}

func preserveRetryResults(ctx context.Context, work *leaseOperation, job jobRecord, recovery OwnerRecoveryResult) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(recovery.ResultRef != nil && recovery.ResultRef.Owner != job.owner, platform.CodeIntegrityError, false, "owner确认结果不属于原任务")
	var encoded, hash string
	err := work.tx.QueryRowContext(ctx, `SELECT result_ref,result_hash FROM job_results WHERE job_id=?`, job.id).Scan(&encoded, &hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return mapQueueDBError(err)
	}
	if encoded != "" {
		var old ObjectRef
		try.RejectIf(json.Unmarshal([]byte(encoded), &old) != nil || old.Sha256 != hash || old.Owner != job.owner, platform.CodeIntegrityError, false, "原任务完整结果引用损坏")
		try.RejectIf(recovery.ResultRef != nil && old != *recovery.ResultRef, platform.CodeIntegrityError, false, "owner确认与原完整结果引用矛盾")
	}
	return work.mergePaidResults(ctx, job.id, recovery.PaidResultRefs, recovery.ResultRef)
}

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

const (
	maxJobStringRunes = 2048
)

// OperationContext 是服务边界构建的可信操作上下文。
// jobs 不从请求正文或客户端字段构造该类型。
type OperationContext = platform.OperationContext

// ObjectRef 是所属服务提供的不可变对象引用。
type ObjectRef = gen.ObjectRef

// ValidateJobSpecInput 是任务入口的纯校验输入。
type ValidateJobSpecInput struct {
	Owner     string
	Type      string
	InputRef  ObjectRef
	DataEpoch platform.Identifier
}

// ValidateJobSpecResult 是任务入口校验结果。
type ValidateJobSpecResult struct {
	Valid bool
}

// registeredJobTypes 由 make gen 生成的任务类型目录（internal/gen/job_types.gen.go，
// 与 config/job-types.json 同源）构建。任务进入持久队列前必须命中 owner/type
// 精确配对，不能只校验 owner 或 type 的任一方。
var registeredJobTypes = buildJobTypeRegistry(gen.JobTypes)

func buildJobTypeRegistry(entries []gen.JobTypeEntry) map[string]map[string]struct{} {
	registry := make(map[string]map[string]struct{}, len(entries))
	for _, entry := range entries {
		types, ok := registry[entry.Owner]
		if !ok {
			types = make(map[string]struct{})
			registry[entry.Owner] = types
		}
		types[entry.Type] = struct{}{}
	}
	return registry
}

// ValidateJobSpec 验证任务入口，不写任务状态、不读写对象内容，也不调用
// 外部服务。当前 epoch 由可信入口装入 op.DataEpoch；不接受客户端自声明的
// epoch 作为运行权威。
func ValidateJobSpec(ctx context.Context, op OperationContext, in ValidateJobSpecInput) (_ ValidateJobSpecResult, caught error) {
	defer try.Return(&caught)
	try.Check(contextError(ctx))
	try.Check(validateJobSpecInput(op, in))
	try.Check(contextError(ctx))
	return ValidateJobSpecResult{Valid: true}, nil
}

func contextError(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "任务校验上下文缺失")
	select {
	case <-ctx.Done():
		try.RejectIf(ctx.Err() == context.DeadlineExceeded, platform.CodeDeadlineExceeded, true, "任务校验已超过截止时间")
		return platform.NewError(platform.CodeCancelled, true, "任务校验已取消")
	default:
		return nil
	}
}

func validateJobSpecInput(op OperationContext, in ValidateJobSpecInput) error {
	if !validJobString(in.Owner) || !validJobString(in.Type) {
		return invalidJob()
	}
	if op.CallerService == "" || op.CallerService != in.Owner {
		return invalidJob()
	}
	if jobs, ok := registeredJobTypes[in.Owner]; !ok || !containsJobType(jobs, in.Type) {
		return invalidJob()
	}
	if err := validateInputRef(in.Owner, in.InputRef); err != nil {
		return err
	}
	if !platform.ValidIdentifier(in.DataEpoch) || !platform.ValidIdentifier(op.DataEpoch) {
		return epochMismatch()
	}
	if in.DataEpoch != op.DataEpoch {
		return epochMismatch()
	}
	return nil
}

func validJobString(value string) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) >= 1 && utf8.RuneCountInString(value) <= maxJobStringRunes
}

func containsJobType(registered map[string]struct{}, jobType string) bool {
	_, ok := registered[jobType]
	return ok
}

func validateInputRef(owner string, ref ObjectRef) error {
	if ref.Owner != owner || !platform.ValidIdentifier(ref.ObjectId) || ref.Version < 0 {
		return invalidJob()
	}
	if !platform.ValidHash(ref.Sha256) || ref.ByteSize < 0 {
		return invalidJob()
	}
	if ref.MediaType == "" {
		return invalidJob()
	}
	if _, _, err := mime.ParseMediaType(ref.MediaType); err != nil {
		return invalidJob()
	}
	return nil
}

func invalidJob() error {
	return platform.NewError(platform.CodeValidation, false, "任务规格不合法")
}

func epochMismatch() error {
	return platform.NewError(platform.CodeVersionMismatch, false, "任务数据代次与当前运行代次不一致")
}
