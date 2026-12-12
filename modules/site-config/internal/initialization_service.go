package siteconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

type ReadInitializationStatusInput struct{}

// ReadInitializationStatus 返回匿名可安全读取的阶段；私有协调标识只
// 附给identity/site-config或同站点超管，不能靠读取状态重新开放注册。
func ReadInitializationStatus(ctx context.Context, op platform.OperationContext, input ReadInitializationStatusInput) (_ gen.ReadInitializationStatusResult, caught error) {
	defer try.Return(&caught)
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开初始化读取事务失败")
	defer tx.Rollback()
	state, initialized, err := store.ReadInitializationRecord(ctx, tx)
	try.Check(err)
	result := gen.ReadInitializationStatusResult{
		Initialized: initialized,
		State: gen.PublicInitializationState{
			Phase:     gen.PublicInitializationStatePhase(state.Phase),
			SafeError: state.SafeError,
		},
	}
	trustedService := op.CallerService == "identity" || op.CallerService == "site-config"
	sameSiteAdmin := op.Actor.Kind == "admin" && slices.Contains(op.Actor.Grants, "superadmin") && op.Actor.SiteID != "" && (state.SiteId == nil || op.Actor.SiteID == *state.SiteId)
	if trustedService || sameSiteAdmin {
		result.Coordination = &state
	}
	return result, nil
}

// ConfigureInitialization 仅接收进程配置边界已校验的部署公开地址。
// 空地址允许既有读取启动，新的初始化在使用时失败关闭。
func (s *ActiveStore) ConfigureInitialization(publicBaseURL string, allowLocalHTTP bool) {
	s.stateMu.Lock()
	s.publicBaseURL = publicBaseURL
	s.allowLocalHTTP = allowLocalHTTP
	s.stateMu.Unlock()
}

// InitializeSite 以唯一超管的已验证会话和siteId启动无AI初始化。
func InitializeSite(ctx context.Context, op platform.OperationContext, input gen.InitializeSiteInput) (_ gen.InitializeSiteResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireInitializationAdmin(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.initializationMu.Lock()
	defer store.initializationMu.Unlock()
	language := try.Value(ValidateLanguageTag(ValidateLanguageTagInput{Language: input.BaseLanguage}))
	if _, ok := platform.FindSiteLanguage(language.Canonical); !ok {
		return gen.InitializeSiteResult{}, platform.NewError(platform.CodeValidation, false, "基准语言只能从预设的站点语言里选")
	}
	requestHash := try.Value(initializationRequestHash(input.Name, language.Canonical))
	receipt := try.Value(ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: op.OperationID, RequestHash: requestHash}))
	state, initialized := try.Pair(store.readCurrentInitialization(ctx))
	if receipt.State != "absent" {
		try.RejectIf(state.OperationId == nil || *state.OperationId != op.OperationID || state.Decision != gen.Commit, platform.CodeConflict, false, "此operationId不是可继续的初始化")
		resumed, err := store.resumeInitializationLocked(ctx, op, op.OperationID)
		return gen.InitializeSiteResult{State: resumed}, err
	}
	try.RejectIf(initialized || state.Decision == gen.Commit, platform.CodeConflict, false, "站点已有初始化commit决定")
	store.stateMu.RLock()
	publicBaseURL := store.publicBaseURL
	store.stateMu.RUnlock()
	try.RejectIf(publicBaseURL == "", platform.CodeDependencyUnavailable, false, "初始化尚未配置可信公开地址")
	prepared := try.Value(PrepareDefaultConfig(PrepareDefaultConfigInput{SiteID: op.Actor.SiteID, Name: input.Name, BaseLanguage: language.Canonical, PublicBaseURL: publicBaseURL, PreparedAt: time.Now().UTC()}))
	operationID, siteID := op.OperationID, op.Actor.SiteID
	preparing := gen.InitializationState{OperationId: &operationID, SiteId: &siteID, Phase: gen.InitializationStatePhasePreparing,
		Decision: gen.None, Revision: state.Revision, UpdatedAt: prepared.Config.UpdatedAt}
	if _, err := PersistInitializationDecision(ctx, op, PersistInitializationDecisionInput{State: preparing, Decision: "commit", ExpectedRevision: state.Revision, PreparedConfig: &prepared.Config, RequestHash: requestHash}); err != nil {
		return gen.InitializeSiteResult{}, err
	}
	resumed, err := store.resumeInitializationLocked(ctx, op, op.OperationID)
	return gen.InitializeSiteResult{State: resumed}, err
}

// ResumeInitialization 只接受同站点管理权限或本域受控启动；原始业务
// 摘要和准备时钟均从持久决定读取，不把恢复请求当成新初始化。
func ResumeInitialization(ctx context.Context, op platform.OperationContext, input gen.ResumeInitializationInput) (gen.ResumeInitializationResult, error) {
	store := currentActiveStore()
	if store == nil {
		return gen.ResumeInitializationResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "active业务库不可用")
	}
	store.initializationMu.Lock()
	defer store.initializationMu.Unlock()
	state, err := store.resumeInitializationLocked(ctx, op, input.OperationId)
	return gen.ResumeInitializationResult{State: state}, err
}

func (s *ActiveStore) resumeInitializationLocked(ctx context.Context, op platform.OperationContext, operationID string) (result gen.InitializationState, resultErr error) {
	state, _, err := s.readCurrentInitialization(ctx)
	if err != nil {
		return state, err
	}
	if state.OperationId == nil || *state.OperationId != operationID || state.SiteId == nil || state.Decision != gen.Commit {
		return state, platform.NewError(platform.CodeConflict, false, "没有可恢复的初始化commit决定")
	}
	startup := op.CallerService == "site-config" && op.Actor.Kind == "service"
	allowed := op.Actor.Kind == "admin" && op.Actor.SessionID != "" && op.Actor.SiteID == *state.SiteId && (slices.Contains(op.Actor.Grants, "superadmin") || slices.Contains(op.Actor.Grants, "site.manage"))
	if !startup && !allowed {
		return state, platform.NewError(platform.CodeForbidden, false, "没有恢复该站点初始化的权限")
	}
	defer func() {
		if resultErr != nil {
			s.blockInitialization(ctx, operationID, resultErr)
		}
	}()
	var configRaw, hash string
	if err := s.db.QueryRowContext(ctx, `SELECT prepared_config_json,prepared_config_hash FROM initialization_decisions WHERE operation_id=? AND decision='commit'`, operationID).Scan(&configRaw, &hash); err != nil {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化完整准备材料缺失")
	}
	if platform.HashBytes([]byte(configRaw)) != hash {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化准备材料hash不一致")
	}
	var prepared gen.SiteConfig
	if err := decodeConfigJSON([]byte(configRaw), &prepared); err != nil {
		return state, err
	}
	originalHash, err := initializationRequestHash(prepared.Name, prepared.BaseLanguage)
	if err != nil {
		return state, err
	}
	var actorID, siteID, epoch, requestHash, revisionID string
	err = s.db.QueryRowContext(ctx, `SELECT actor_id,site_id,data_epoch,request_hash,revision_id FROM config_operations WHERE operation_id=?`, operationID).Scan(&actorID, &siteID, &epoch, &requestHash, &revisionID)
	if err != nil || siteID != *state.SiteId || requestHash != originalHash {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化原始业务请求回执不一致")
	}
	if epoch != op.DataEpoch {
		return state, platform.NewError(platform.CodeVersionMismatch, false, "初始化属于其他dataEpoch")
	}
	if state.Phase == gen.InitializationStatePhaseCompleted {
		if err := s.verifyConfigHead(ctx); err != nil {
			return state, err
		}
		return state, nil
	}
	originalOp := op
	originalOp.OperationID = operationID
	originalOp.Actor.SubjectID, originalOp.Actor.SiteID = actorID, siteID
	config := prepared
	config.Initialized, config.Revision, config.Home.Revision = true, 1, 1
	written, err := WriteConfigRevision(ctx, originalOp, WriteConfigRevisionInput{Config: config, RevisionId: revisionID})
	if err != nil {
		return state, err
	}
	if _, err := CommitConfigHead(ctx, originalOp, CommitConfigHeadInput{Object: written.Object, ExpectedRevision: 0, RequestHash: requestHash, Initialization: true,
		ChangedSections: []string{"identity", "home", "seo", "security", "limits", "language"}}); err != nil {
		return state, err
	}
	return s.completeInitialization(ctx, operationID, epoch)
}

// AbortInitialization 不撤销commit、不删除身份账号、不重新开放注册。
func AbortInitialization(ctx context.Context, op platform.OperationContext, input gen.AbortInitializationInput) (_ gen.AbortInitializationResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireInitializationAdmin(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.initializationMu.Lock()
	defer store.initializationMu.Unlock()
	requestHash := try.Value(hashInput(struct {
		Kind             string       `json:"kind"`
		OperationID      string       `json:"operationId"`
		ExpectedRevision gen.Revision `json:"expectedRevision"`
	}{"abort", input.OperationId, input.ExpectedRevision}))
	receipt := try.Value(ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: input.OperationId, RequestHash: requestHash}))
	if receipt.State == "committed" {
		var raw string
		try.RejectIf(store.db.QueryRowContext(ctx, `SELECT result_state_json FROM config_operations WHERE operation_id=?`, input.OperationId).Scan(&raw) != nil, platform.CodeIntegrityError, false, "取消初始化原始结果缺失")
		state, err := decodeInitializationState(raw)
		return gen.AbortInitializationResult{State: state}, err
	}
	state, _ := try.Pair(store.readCurrentInitialization(ctx))
	try.RejectIf(state.Decision == gen.Commit, platform.CodeConflict, false, "初始化commit决定不可撤销，须恢复完成")
	operationID, siteID := input.OperationId, op.Actor.SiteID
	preparing := gen.InitializationState{OperationId: &operationID, SiteId: &siteID, Phase: gen.InitializationStatePhasePreparing, Decision: gen.None, Revision: input.ExpectedRevision, UpdatedAt: time.Now().UTC()}
	decision := try.Value(PersistInitializationDecision(ctx, op, PersistInitializationDecisionInput{State: preparing, Decision: "abort", ExpectedRevision: input.ExpectedRevision, RequestHash: requestHash}))
	return gen.AbortInitializationResult{State: decision.State}, nil
}

func requireInitializationAdmin(op platform.OperationContext) error {
	if op.Actor.Kind != "admin" || op.Actor.SessionID == "" || op.Actor.SubjectID == "" || op.Actor.SiteID == "" || !slices.Contains(op.Actor.Grants, "superadmin") {
		return platform.NewError(platform.CodeForbidden, false, "初始化要求已注册唯一超管会话")
	}
	return nil
}

func initializationRequestHash(name, language string) (string, error) {
	return hashInput(struct {
		Kind         string `json:"kind"`
		Name         string `json:"name"`
		BaseLanguage string `json:"baseLanguage"`
	}{"initialize", name, language})
}
func configRevisionID(epoch, siteID, operationID string) string {
	return platform.HashBytes([]byte(epoch + "\x00" + siteID + "\x00" + operationID))
}

func (s *ActiveStore) readCurrentInitialization(ctx context.Context) (gen.InitializationState, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return gen.InitializationState{}, false, platform.NewError(platform.CodeDependencyUnavailable, true, "打开初始化读取事务失败")
	}
	defer tx.Rollback()
	return s.ReadInitializationRecord(ctx, tx)
}

func (s *ActiveStore) completeInitialization(ctx context.Context, operationID, epoch string) (gen.InitializationState, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return gen.InitializationState{}, platform.NewError(platform.CodeDependencyUnavailable, true, "打开初始化完成事务失败")
	}
	defer tx.Rollback()
	state, _, err := s.ReadInitializationRecord(ctx, tx)
	if err != nil {
		return state, err
	}
	if state.OperationId == nil || *state.OperationId != operationID || state.Decision != gen.Commit || (state.Phase != gen.InitializationStatePhaseConfigCommitted && state.Phase != gen.InitializationStatePhaseBlocked) || state.ConfigRevision != 1 {
		return state, platform.NewError(platform.CodeIntegrityError, false, "配置权威文件尚未完成提交")
	}
	state.Phase, state.SafeError, state.Revision, state.UpdatedAt = gen.InitializationStatePhaseCompleted, nil, state.Revision+1, time.Now().UTC()
	raw, err := json.Marshal(state)
	if err != nil {
		return state, platform.NewError(platform.CodeIntegrityError, false, "编码初始化完成状态失败")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE initialization_state SET revision=?,state_json=? WHERE singleton=1 AND operation_id=?`, state.Revision, string(raw), operationID); err != nil {
		return state, platform.NewError(platform.CodeDependencyUnavailable, true, "保存初始化完成状态失败")
	}
	result, err := tx.ExecContext(ctx, `UPDATE site_config_state SET initialized=1 WHERE singleton=1 AND data_epoch=? AND config_revision=1 AND initialized=0`, epoch)
	if err != nil {
		return state, platform.NewError(platform.CodeDependencyUnavailable, true, "保存初始化完成水位失败")
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return state, platform.NewError(platform.CodeVersionMismatch, false, "初始化完成CAS失败")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_operations SET result_state_json=? WHERE operation_id=?`, string(raw), operationID); err != nil {
		return state, platform.NewError(platform.CodeDependencyUnavailable, true, "保存初始化原始结果失败")
	}
	if err := tx.Commit(); err != nil {
		return state, platform.NewError(platform.CodeDependencyUnavailable, true, "提交初始化完成状态失败")
	}
	return state, nil
}

func (s *ActiveStore) blockInitialization(ctx context.Context, operationID string, cause error) {
	// 已取消的请求不脱离ctx继续写；下次同operation恢复会再次核对决定。
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	state, initialized, err := s.ReadInitializationRecord(ctx, tx)
	if err != nil || initialized || state.OperationId == nil || *state.OperationId != operationID {
		return
	}
	safe := problem.FromError(cause, operationID)
	state.Phase, state.Revision, state.UpdatedAt = gen.InitializationStatePhaseBlocked, state.Revision+1, time.Now().UTC()
	state.SafeError = &gen.Problem{Type: safe.Type, Title: safe.Title, Status: safe.Status, Code: gen.ErrorCode(safe.Code), Detail: safe.Detail, RequestId: safe.RequestID, Retryable: safe.Retryable}
	raw, err := json.Marshal(state)
	if err != nil {
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE initialization_state SET revision=?,state_json=? WHERE singleton=1 AND operation_id=?`, state.Revision, string(raw), operationID); err != nil {
		return
	}
	_ = tx.Commit()
}

// ReadTransaction 只允许读取本域active事务，不跨域暴露数据库句柄。
type ReadTransaction = queryer

type PersistInitializationDecisionInput struct {
	State            gen.InitializationState `json:"state"`
	Decision         string                  `json:"decision"`
	ExpectedRevision gen.Revision            `json:"expectedRevision"`
	RequestHash      gen.Hash                `json:"requestHash"`
	PreparedConfig   *gen.SiteConfig         `json:"preparedConfig"`
}

type PersistInitializationDecisionResult struct {
	State gen.InitializationState `json:"state"`
}

// PersistInitializationDecision 仅供本域已授权用例调用。决定和完整准备
// 配置在同一FULL同步事务提交，返回后仍须由恢复用例提交settings权威文件。
func PersistInitializationDecision(ctx context.Context, op platform.OperationContext, input PersistInitializationDecisionInput) (_ PersistInitializationDecisionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.State.OperationId == nil || input.State.SiteId == nil, platform.CodeConflict, false, "初始化决定缺少协调标识")
	try.RejectIf(op.Actor.SiteID != "" && op.Actor.SiteID != *input.State.SiteId, platform.CodeForbidden, false, "初始化站点与委托主体不一致")
	prepared, configHash := try.Pair(prepareInitializationBytes(input))
	requestHash := try.Value(hashInput(struct {
		OperationID string `json:"operationId"`
		SiteID      string `json:"siteId"`
		Decision    string `json:"decision"`
		ConfigHash  string `json:"configHash"`
	}{*input.State.OperationId, *input.State.SiteId, input.Decision, configHash}))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	tx, err := store.db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开初始化决定事务失败")
	defer tx.Rollback()
	var dataEpoch string
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT data_epoch FROM site_config_state WHERE singleton=1`).Scan(&dataEpoch) != nil, platform.CodeIntegrityError, false, "active初始化水位不可读")
	try.RejectIf(op.DataEpoch != dataEpoch, platform.CodeVersionMismatch, false, "初始化dataEpoch已改变")
	if state, found, err := readInitializationDecision(ctx, tx, *input.State.OperationId, requestHash); err != nil {
		return PersistInitializationDecisionResult{}, err
	} else if found {
		var actorID, siteID, epoch, originalHash string
		err := tx.QueryRowContext(ctx, `SELECT actor_id,site_id,data_epoch,request_hash FROM config_operations WHERE operation_id=?`, *state.OperationId).Scan(&actorID, &siteID, &epoch, &originalHash)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "初始化决定缺少原始身份回执")
		try.RejectIf(actorID != op.Actor.SubjectID || siteID != *input.State.SiteId || epoch != op.DataEpoch || originalHash != input.RequestHash, platform.CodeConflict, false, "初始化operationId被不同请求或主体复用")
		return PersistInitializationDecisionResult{State: state}, nil
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return PersistInitializationDecisionResult{}, err
	}
	current, initialized, err := store.ReadInitializationRecord(ctx, tx)
	try.Check(err)
	try.RejectIf(current.Revision != input.ExpectedRevision || input.State.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "初始化revision已改变")
	try.RejectIf(initialized || current.Decision == gen.Commit, platform.CodeConflict, false, "已有不可反悔的初始化commit决定")
	try.RejectIf(current.SiteId != nil && *current.SiteId != *input.State.SiteId, platform.CodeConflict, false, "初始化站点已被保留")
	try.RejectIf(current.OperationId != nil && *current.OperationId == *input.State.OperationId, platform.CodeIntegrityError, false, "当前初始化状态缺少决定回执")
	try.RejectIf(input.State.Phase != gen.InitializationStatePhasePreparing || input.State.Decision != gen.None || input.State.ConfigRevision != 0 || input.State.SafeError != nil, platform.CodeConflict, false, "初始化准备阶段不完整")
	next := input.State
	next.Decision = gen.InitializationStateDecision(input.Decision)
	next.Revision = current.Revision + 1
	next.UpdatedAt = time.Now().UTC()
	if input.Decision == "abort" {
		next.Phase = gen.InitializationStatePhaseAborted
	}
	stateJSON, err := json.Marshal(next)
	try.RejectIf(err != nil, platform.CodeInternal, false, "编码初始化决定失败")
	var preparedValue, hashValue any
	if prepared != nil {
		preparedValue, hashValue = string(prepared), configHash
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO initialization_decisions
		(operation_id,site_id,decision,request_hash,decision_state_json,prepared_config_json,prepared_config_hash,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, *next.OperationId, *next.SiteId, input.Decision, requestHash, string(stateJSON), preparedValue, hashValue, next.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
		return PersistInitializationDecisionResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "持久化初始化决定失败")
	}
	revisionID := configRevisionID(op.DataEpoch, *next.SiteId, *next.OperationId)
	operationState := "in_progress"
	if input.Decision == "abort" {
		operationState = "committed"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO config_operations(operation_id,actor_id,site_id,data_epoch,request_hash,state,revision_id) VALUES(?,?,?,?,?,?,?)`, *next.OperationId, op.Actor.SubjectID, *next.SiteId, op.DataEpoch, input.RequestHash, operationState, revisionID); err != nil {
		return PersistInitializationDecisionResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "持久化初始化原始请求回执失败")
	}
	if input.Decision == "abort" {
		if _, err := tx.ExecContext(ctx, `UPDATE config_operations SET result_state_json=? WHERE operation_id=?`, string(stateJSON), *next.OperationId); err != nil {
			return PersistInitializationDecisionResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "保存取消初始化回执失败")
		}
	}
	if current.Revision == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO initialization_state(singleton,operation_id,revision,state_json) VALUES(1,?,?,?)`, *next.OperationId, next.Revision, string(stateJSON))
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE initialization_state SET operation_id=?,revision=?,state_json=? WHERE singleton=1 AND revision=?`, *next.OperationId, next.Revision, string(stateJSON), input.ExpectedRevision)
		if err == nil {
			count, countErr := result.RowsAffected()
			try.RejectIf(countErr != nil || count != 1, platform.CodeVersionMismatch, false, "初始化revision已改变")
		}
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "持久化初始化状态失败")
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "提交初始化决定失败")
	return PersistInitializationDecisionResult{State: next}, nil
}

// ReadInitializationRecord 在调用方事务内读取完整协调状态；公开字段裁剪
// 留给ReadInitializationStatus，数据库未知字段或水位矛盾一律失败关闭。
func (s *ActiveStore) ReadInitializationRecord(ctx context.Context, q ReadTransaction) (_ gen.InitializationState, _ bool, caught error) {
	defer try.Return(&caught)
	var initialized, configRevision int64
	var updatedAt string
	try.RejectIf(q.QueryRowContext(ctx, `SELECT initialized,config_revision,updated_at FROM site_config_state WHERE singleton=1`).Scan(&initialized, &configRevision, &updatedAt) != nil, platform.CodeDependencyUnavailable, true, "读取初始化水位失败")
	var operationID, stateJSON, siteID, decision string
	var revision int64
	var configJSON, configHash sql.NullString
	err := q.QueryRowContext(ctx, `SELECT s.operation_id,s.revision,s.state_json,d.site_id,d.decision,d.prepared_config_json,d.prepared_config_hash FROM initialization_state s LEFT JOIN initialization_decisions d ON d.operation_id=s.operation_id WHERE s.singleton=1`).Scan(&operationID, &revision, &stateJSON, &siteID, &decision, &configJSON, &configHash)
	if errors.Is(err, sql.ErrNoRows) {
		try.RejectIf(initialized != 0 || configRevision != 0, platform.CodeIntegrityError, false, "已初始化配置缺少协调记录")
		createdAt, err := time.Parse(time.RFC3339Nano, updatedAt)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "初始化时间不合法")
		return gen.InitializationState{Phase: gen.InitializationStatePhaseUninitialized, Decision: gen.None, UpdatedAt: createdAt}, false, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取初始化协调状态失败")
	state, err := decodeInitializationState(stateJSON)
	try.Check(err)
	try.Check(validateInitializationMaterial(state, operationID, siteID, decision, configJSON, configHash))
	try.RejectIf((initialized != 0 && initialized != 1) || state.Revision != gen.Revision(revision) || (state.ConfigRevision != gen.Revision(configRevision) && (state.Phase != gen.InitializationStatePhaseCompleted || state.ConfigRevision > gen.Revision(configRevision))) || (state.Phase == gen.InitializationStatePhaseCompleted) != (initialized == 1), platform.CodeIntegrityError, false, "初始化协调状态与active水位不一致")
	return state, initialized == 1, nil
}

func prepareInitializationBytes(input PersistInitializationDecisionInput) (_ []byte, _ string, caught error) {
	defer try.Return(&caught)
	if input.Decision == "abort" {
		try.RejectIf(input.PreparedConfig != nil, platform.CodeConflict, false, "abort不得附准备配置")
		return nil, "", nil
	}
	try.RejectIf(input.Decision != "commit" || input.PreparedConfig == nil, platform.CodeConflict, false, "commit缺少完整准备配置")
	config := input.PreparedConfig
	try.RejectIf(config.SiteId != *input.State.SiteId || config.Initialized || config.Revision != 0 || config.Home.Revision != 0, platform.CodeConflict, false, "准备配置与初始化状态不一致")
	raw, err := json.Marshal(config)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "准备配置无法序列化")
	// 联合类型内部保存RawMessage；重新按map排序所有对象键，保证字段
	// 顺序变化不会改变同一准备配置的幂等摘要。
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&value) != nil, platform.CodeIntegrityError, false, "准备配置无法规范序列化")
	raw, err = json.Marshal(value)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "准备配置无法规范序列化")
	return raw, platform.HashBytes(raw), nil
}

func readInitializationDecision(ctx context.Context, q ReadTransaction, operationID, requestHash string) (_ gen.InitializationState, _ bool, caught error) {
	defer try.Return(&caught)
	var storedHash, stateJSON, siteID, decision string
	var configJSON, configHash sql.NullString
	err := q.QueryRowContext(ctx, `SELECT request_hash,decision_state_json,site_id,decision,prepared_config_json,prepared_config_hash FROM initialization_decisions WHERE operation_id=?`, operationID).Scan(&storedHash, &stateJSON, &siteID, &decision, &configJSON, &configHash)
	if errors.Is(err, sql.ErrNoRows) {
		return gen.InitializationState{}, false, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取初始化决定回执失败")
	try.RejectIf(storedHash != requestHash, platform.CodeConflict, false, "初始化operationId被不同请求复用")
	state, err := decodeInitializationState(stateJSON)
	try.Check(err)
	try.Check(validateInitializationMaterial(state, operationID, siteID, decision, configJSON, configHash))
	return state, true, nil
}

func validateInitializationMaterial(state gen.InitializationState, operationID, siteID, decision string, configJSON, configHash sql.NullString) error {
	if state.OperationId == nil || *state.OperationId != operationID || state.SiteId == nil || *state.SiteId != siteID || string(state.Decision) != decision || (state.Decision == gen.Commit && (!configJSON.Valid || !configHash.Valid || platform.HashBytes([]byte(configJSON.String)) != configHash.String)) || (state.Decision == gen.Abort && (configJSON.Valid || configHash.Valid)) {
		return platform.NewError(platform.CodeIntegrityError, false, "初始化决定与准备配置哈希不一致")
	}
	return nil
}

func decodeInitializationState(raw string) (gen.InitializationState, error) {
	var state gen.InitializationState
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化状态格式不合法")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化状态包含多余内容")
	}
	if state.OperationId == nil || !platform.ValidIdentifier(*state.OperationId) || state.SiteId == nil || !platform.ValidIdentifier(*state.SiteId) || state.Revision < 1 || state.ConfigRevision < 0 || state.UpdatedAt.IsZero() {
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化状态字段不合法")
	}
	switch state.Decision {
	case gen.Commit:
		if state.Phase != gen.InitializationStatePhasePreparing && state.Phase != gen.InitializationStatePhaseConfigCommitted && state.Phase != gen.InitializationStatePhaseCompleted && state.Phase != gen.InitializationStatePhaseBlocked {
			return state, platform.NewError(platform.CodeIntegrityError, false, "初始化commit阶段不合法")
		}
	case gen.Abort:
		if state.Phase != gen.InitializationStatePhaseAborting && state.Phase != gen.InitializationStatePhaseAborted {
			return state, platform.NewError(platform.CodeIntegrityError, false, "初始化abort阶段不合法")
		}
	default:
		return state, platform.NewError(platform.CodeIntegrityError, false, "初始化决定不合法")
	}
	return state, nil
}

// PrepareDefaultConfigInput 的部署地址和时钟由可信用例显式传入；
// 纯函数不读取环境、请求Host或当前时间。
type PrepareDefaultConfigInput struct {
	SiteID        gen.Identifier `json:"siteId"`
	Name          string         `json:"name"`
	PublicBaseURL gen.SafeURL    `json:"publicBaseURL"`
	BaseLanguage  string         `json:"baseLanguage,omitempty"`
	PreparedAt    time.Time      `json:"preparedAt"`
}

type PrepareDefaultConfigResult struct {
	Config gen.SiteConfig `json:"config"`
}

// PrepareDefaultConfig 生成可持久恢复的完整准备配置；返回值尚未发布，
// initialized 与修订水位只有后续权威文件提交才能推进。
func PrepareDefaultConfig(input PrepareDefaultConfigInput) (_ PrepareDefaultConfigResult, caught error) {
	defer try.Return(&caught)
	language := input.BaseLanguage
	if language == "" {
		language = "zh-Hans"
	}
	normalized := try.Value(ValidateLanguageTag(ValidateLanguageTagInput{Language: language}))
	var background gen.HeroBackground
	try.Check(background.FromHeroBackground3(gen.HeroBackground3{Kind: "theme"}))
	return PrepareDefaultConfigResult{Config: gen.SiteConfig{
		SiteId:          input.SiteID,
		Name:            input.Name,
		ThemeColor:      "#2563EB",
		PublicBaseURL:   input.PublicBaseURL,
		BaseLanguage:    normalized.Canonical,
		TitleTemplate:   "{title} | {site}",
		IndexingEnabled: true,
		Home: gen.HomeConfig{
			MainTitle:      input.Name,
			BackgroundText: "Welcome To",
			Buttons:        []gen.HeroButton{},
			Background:     background,
			TextColor:      "light",
		},
		Footer: gen.FooterConfig{
			Links:         []gen.FooterLink{},
			SourceCodeURL: "https://github.com/Uniseem/nice-wiki",
		},
		ResourceLimits: gen.ResourceLimits{
			MaxDocumentBytes:     16 << 20,
			MaxUploadBytes:       128 << 20,
			SiteStorageBytes:     10 << 30,
			MaxUploadConcurrency: 4,
		},
		SecurityPolicy: gen.SecurityPolicy{
			PreviewTTLSeconds:         900,
			SessionAbsoluteTTLSeconds: 604800,
		},
		UpdatedAt: input.PreparedAt.UTC(),
	}}, nil
}
