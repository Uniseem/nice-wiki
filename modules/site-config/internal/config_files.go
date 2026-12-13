package siteconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

// 配置文件格式版本。v2 起首页背景可以是“跟随主题”；v1 文件仍可读，读取已提交修订时由 migrateConfigV1 升级。
const configSchemaVersion = 2

// 配置入口总界同样适用于本域持久JSON，损坏文件不能无限读入内存。
const maxConfigFileBytes = 16 << 20

type configDocument struct {
	SchemaVersion int            `json:"schemaVersion"`
	Config        gen.SiteConfig `json:"config"`
}

type configCommitRecord struct {
	SiteID           gen.Identifier `json:"siteId"`
	RevisionID       gen.Identifier `json:"revisionId"`
	Object           gen.ObjectRef  `json:"object"`
	ExpectedRevision gen.Revision   `json:"expectedRevision"`
	OperationID      gen.Identifier `json:"operationId"`
	ActorID          gen.Identifier `json:"actorId"`
	RequestHash      gen.Hash       `json:"requestHash"`
	DataEpoch        gen.Identifier `json:"dataEpoch"`
	Initialization   bool           `json:"initialization"`
	ChangedSections  []string       `json:"changedSections"`
}

type WriteConfigRevisionInput struct {
	Config     gen.SiteConfig `json:"config"`
	RevisionId gen.Identifier `json:"revisionId"`
}

type WriteConfigRevisionResult struct {
	Object gen.ObjectRef `json:"object"`
}

type CommitConfigHeadInput struct {
	Object           gen.ObjectRef `json:"object"`
	ExpectedRevision gen.Revision  `json:"expectedRevision"`
	RequestHash      gen.Hash      `json:"requestHash"`
	Initialization   bool          `json:"initialization"`
	ChangedSections  []string      `json:"changedSections"`
}

type CommitConfigHeadResult struct {
	Config gen.SiteConfig `json:"config"`
}

type RecoverConfigJournalInput struct{}
type RecoverConfigJournalResult struct {
	CommittedCount   int `json:"committedCount"`
	QuarantinedCount int `json:"quarantinedCount"`
}

var configSchema struct {
	sync.Once
	schema *openapi3.Schema
	err    error
}

// WriteConfigRevision 持久不可变正文，SQL 提交成功后才对外公开。
func WriteConfigRevision(ctx context.Context, op platform.OperationContext, input WriteConfigRevisionInput) (_ WriteConfigRevisionResult, caught error) {
	defer try.Return(&caught)
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	try.RejectIf(!configPathID(input.Config.SiteId) || !configPathID(input.RevisionId), platform.CodeIntegrityError, false, "配置文件标识不合法")
	raw := try.Value(canonicalConfigJSON(configDocument{SchemaVersion: configSchemaVersion, Config: input.Config}))
	object := gen.ObjectRef{Owner: "site-config", ObjectId: input.RevisionId, Version: input.Config.Revision,
		Sha256: platform.HashBytes(raw), ByteSize: len(raw), MediaType: "application/json"}
	try.Value(decodeConfigDocument(raw, object))
	store.configMu.Lock()
	defer store.configMu.Unlock()
	try.Check(writeConfigFile(configObjectPath(store.activeRoot, input.Config.SiteId, input.RevisionId), raw, true))
	return WriteConfigRevisionResult{Object: object}, nil
}

// CommitConfigHead 在 SQL 事务内同时保存配置索引、当前水位、回执和事件。
func CommitConfigHead(ctx context.Context, op platform.OperationContext, input CommitConfigHeadInput) (_ CommitConfigHeadResult, caught error) {
	defer try.Return(&caught)
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.configMu.Lock()
	defer store.configMu.Unlock()
	try.RejectIf(input.Object.Owner != "site-config" || input.Object.ObjectId == "" || input.Object.MediaType != "application/json", platform.CodeIntegrityError, false, "配置提交对象不合法")
	raw, err := readConfigFile(configObjectPath(store.activeRoot, op.Actor.SiteID, input.Object.ObjectId))
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "配置正文缺失")
	config := try.Value(decodeCommittedConfig(raw, input.Object))
	record := configCommitRecord{SiteID: config.SiteId, RevisionID: input.Object.ObjectId, Object: input.Object, ExpectedRevision: input.ExpectedRevision,
		OperationID: op.OperationID, ActorID: op.Actor.SubjectID, RequestHash: input.RequestHash, DataEpoch: op.DataEpoch,
		Initialization: input.Initialization, ChangedSections: input.ChangedSections}
	tx, err := store.db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开配置提交事务失败")
	defer tx.Rollback()
	// 先取得SQLite写锁，跨进程CAS不能只靠Go互斥锁。
	try.RejectIf(platform.Exec(ctx, tx, `UPDATE site_config_state SET singleton=singleton WHERE singleton=1`) != nil, platform.CodeDependencyUnavailable, true, "取得配置提交写锁失败")
	// 相同operation的并发调用可能晚于另一个新修订到达，返回原结果。
	var receiptState, receiptActor, receiptSite, receiptEpoch, receiptHash string
	var receiptRevision sql.NullInt64
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT state,actor_id,site_id,data_epoch,request_hash,result_revision FROM config_operations WHERE operation_id=?`, op.OperationID).Scan(&receiptState, &receiptActor, &receiptSite, &receiptEpoch, &receiptHash, &receiptRevision) != nil, platform.CodeIntegrityError, false, "配置提交缺少原始操作回执")
	try.RejectIf(receiptActor != record.ActorID || receiptSite != record.SiteID || receiptEpoch != record.DataEpoch || receiptHash != record.RequestHash, platform.CodeConflict, false, "配置操作主体或原始请求不一致")
	if receiptState == "committed" {
		var activeEpoch string
		if err := tx.QueryRowContext(ctx, `SELECT data_epoch FROM site_config_state WHERE singleton=1`).Scan(&activeEpoch); err != nil || activeEpoch != op.DataEpoch {
			return CommitConfigHeadResult{}, platform.NewError(platform.CodeVersionMismatch, false, "配置操作不属于活动dataEpoch")
		}
		decided := try.Value(readConfigCommit(ctx, tx, record.RevisionID))
		try.RejectIf(!receiptRevision.Valid || receiptRevision.Int64 != int64(config.Revision) || !try.Value(sameCanonical(decided, record)), platform.CodeIntegrityError, false, "配置原始成功回执与提交索引不一致")
		return CommitConfigHeadResult{Config: config}, nil
	}
	try.Check(store.checkConfigCommit(ctx, tx, record, config))
	try.Value(CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}))
	try.Check(store.checkHomeConfigCommit(ctx, tx, record, config))
	try.Check(store.applyConfigCommit(ctx, tx, record, config))
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "提交配置水位失败，须按原操作恢复")
	return CommitConfigHeadResult{Config: config}, nil
}

// RecoverConfigJournal 校验当前 SQL 索引指向的不可变正文。
func RecoverConfigJournal(ctx context.Context, op platform.OperationContext, input RecoverConfigJournalInput) (result RecoverConfigJournalResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "site-config" || op.Actor.Kind != "service", platform.CodeForbidden, false, "配置恢复仅允许本域受控启动")
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.configMu.Lock()
	defer store.configMu.Unlock()
	var siteID, revisionID sql.NullString
	var revision int
	try.RejectIf(store.db.QueryRowContext(ctx, `SELECT site_id,config_revision_id,config_revision FROM site_config_state WHERE singleton=1`).Scan(&siteID, &revisionID, &revision) != nil, platform.CodeDependencyUnavailable, true, "读取配置水位失败")
	if revision > 0 {
		try.RejectIf(!siteID.Valid || !revisionID.Valid, platform.CodeIntegrityError, false, "配置水位缺少引用")
		tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开配置恢复事务失败")
		defer tx.Rollback()
		_, record, _, err := store.readIndexedConfig(ctx, tx, revisionID.String)
		try.Check(err)
		try.RejectIf(record.SiteID != siteID.String || record.Object.Version != gen.Revision(revision), platform.CodeIntegrityError, false, "配置索引与水位不一致")
		result.CommittedCount = revision
	}
	store.stateMu.Lock()
	store.configRecovered = true
	store.stateMu.Unlock()
	return result, nil
}

func (s *ActiveStore) checkConfigCommit(ctx context.Context, tx *sql.Tx, record configCommitRecord, config gen.SiteConfig) (caught error) {
	defer try.Return(&caught)
	var epoch string
	var site sql.NullString
	var revision int64
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT data_epoch,site_id,config_revision FROM site_config_state WHERE singleton=1`).Scan(&epoch, &site, &revision) != nil, platform.CodeIntegrityError, false, "配置当前水位不可读")
	try.RejectIf(epoch != record.DataEpoch, platform.CodeVersionMismatch, false, "配置dataEpoch已变化")
	try.RejectIf(record.SiteID != config.SiteId || record.Object.Version != record.ExpectedRevision+1 || (site.Valid && site.String != record.SiteID), platform.CodeIntegrityError, false, "配置提交站点或修订不一致")
	try.RejectIf(revision != int64(record.ExpectedRevision) && revision != int64(record.Object.Version), platform.CodeVersionMismatch, false, "配置expectedRevision已变化")
	var receiptActor, receiptSite, receiptEpoch, receiptHash string
	if err := tx.QueryRowContext(ctx, `SELECT actor_id,site_id,data_epoch,request_hash FROM config_operations WHERE operation_id=?`, record.OperationID).Scan(&receiptActor, &receiptSite, &receiptEpoch, &receiptHash); err != nil || receiptActor != record.ActorID || receiptSite != record.SiteID || receiptEpoch != record.DataEpoch || receiptHash != record.RequestHash {
		return platform.NewError(platform.CodeIntegrityError, false, "配置决定缺少一致的原始操作回执")
	}
	if revision == int64(record.Object.Version) {
		var revisionID, hash string
		try.RejectIf(tx.QueryRowContext(ctx, `SELECT revision_id,sha256 FROM config_revision_index WHERE site_id=? AND revision=?`, record.SiteID, revision).Scan(&revisionID, &hash) != nil || revisionID != record.RevisionID || hash != record.Object.Sha256, platform.CodeConflict, false, "配置修订已由另一操作提交")
	}
	return nil
}

func (s *ActiveStore) applyConfigCommit(ctx context.Context, tx *sql.Tx, record configCommitRecord, config gen.SiteConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(platform.Exec(ctx, tx, `INSERT INTO config_revision_index(site_id,revision_id,object_id,sha256,byte_size,revision,committed_at) VALUES(?,?,?,?,?,?,?)`,
		record.SiteID, record.RevisionID, record.Object.ObjectId, record.Object.Sha256, record.Object.ByteSize, config.Revision, config.UpdatedAt.UTC().Format(time.RFC3339Nano)) != nil, platform.CodeDependencyUnavailable, true, "写入配置修订索引失败")
	changed, err := tx.ExecContext(ctx, `UPDATE site_config_state SET site_id=?,config_revision=?,config_revision_id=?,updated_at=? WHERE singleton=1 AND data_epoch=? AND config_revision=?`,
		record.SiteID, config.Revision, record.RevisionID, config.UpdatedAt.UTC().Format(time.RFC3339Nano), record.DataEpoch, record.ExpectedRevision)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "保存配置水位失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "配置CAS失败")
	operation := platform.OperationContext{OperationID: record.OperationID, DataEpoch: record.DataEpoch}
	try.Value(PublishConfigEvent(ctx, operation, tx, PublishConfigEventInput{EventId: record.RevisionID, Event: ConfigChanged{
		SiteId: config.SiteId, ConfigRevision: config.Revision, BaseLanguage: config.BaseLanguage, HomeRevision: config.Home.Revision,
		ChangedSections: record.ChangedSections, OccurredAt: config.UpdatedAt,
	}}))
	if record.Initialization {
		state, _ := try.Pair(s.readInitializationRecordBeforeConfig(ctx, tx, record))
		state.Phase, state.ConfigRevision, state.Revision = gen.InitializationStatePhaseConfigCommitted, config.Revision, state.Revision+1
		state.SafeError, state.UpdatedAt = nil, time.Now().UTC()
		raw, err := json.Marshal(state)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "编码配置初始化状态失败")
		try.RejectIf(platform.Exec(ctx, tx, `UPDATE initialization_state SET revision=?,state_json=? WHERE singleton=1 AND operation_id=?`, state.Revision, string(raw), record.OperationID) != nil, platform.CodeDependencyUnavailable, true, "保存配置初始化阶段失败")
	}
	try.Check(markHomeConfigCommitted(ctx, tx, record.OperationID))
	try.Check(s.finishAnnouncementCommit(ctx, tx, record, config))
	sections := try.Value(json.Marshal(record.ChangedSections))
	try.RejectIf(platform.Exec(ctx, tx, `UPDATE config_operations SET state='committed',result_revision=?,expected_revision=?,initialization=?,changed_sections=? WHERE operation_id=? AND request_hash=?`,
		config.Revision, record.ExpectedRevision, platform.BoolInt(record.Initialization), string(sections), record.OperationID, record.RequestHash) != nil, platform.CodeDependencyUnavailable, true, "保存配置回执失败")
	return nil
}

// 此时SQL配置水位刚推进，协调JSON仍是preparing，故不走跨表水位校验。
func (s *ActiveStore) readInitializationRecordBeforeConfig(ctx context.Context, tx *sql.Tx, record configCommitRecord) (gen.InitializationState, bool, error) {
	var raw, decision, siteID string
	var configJSON, configHash sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT s.state_json,d.decision,d.site_id,d.prepared_config_json,d.prepared_config_hash FROM initialization_state s JOIN initialization_decisions d ON d.operation_id=s.operation_id WHERE s.operation_id=?`, record.OperationID).Scan(&raw, &decision, &siteID, &configJSON, &configHash); err != nil {
		return gen.InitializationState{}, false, platform.NewError(platform.CodeIntegrityError, false, "初始化commit决定缺失")
	}
	state, err := decodeInitializationState(raw)
	if err != nil {
		return state, false, err
	}
	if err := validateInitializationMaterial(state, record.OperationID, siteID, decision, configJSON, configHash); err != nil {
		return state, false, err
	}
	if state.Decision != gen.Commit || state.ConfigRevision != record.ExpectedRevision || *state.SiteId != record.SiteID {
		return state, false, platform.NewError(platform.CodeIntegrityError, false, "初始化决定与配置提交不一致")
	}
	return state, false, nil
}

func readConfigCommit(ctx context.Context, q ReadTransaction, revisionID string) (_ configCommitRecord, caught error) {
	defer try.Return(&caught)
	var record configCommitRecord
	var operationID string
	var expected, initialization int
	var sections string
	err := q.QueryRowContext(ctx, `SELECT o.operation_id,o.site_id,o.revision_id,i.object_id,i.sha256,i.byte_size,i.revision,o.actor_id,o.data_epoch,o.request_hash,o.expected_revision,o.initialization,o.changed_sections
        FROM config_operations o JOIN config_revision_index i ON i.revision_id=o.revision_id AND i.site_id=o.site_id
        WHERE o.revision_id=? AND o.state='committed'`, revisionID).
		Scan(&operationID, &record.SiteID, &record.RevisionID, &record.Object.ObjectId, &record.Object.Sha256, &record.Object.ByteSize, &record.Object.Version,
			&record.ActorID, &record.DataEpoch, &record.RequestHash, &expected, &initialization, &sections)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "配置修订尚无提交回执")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取配置提交回执失败")
	record.Object.Owner, record.Object.MediaType = "site-config", "application/json"
	record.OperationID = gen.Identifier(operationID)
	record.ExpectedRevision, record.Initialization = gen.Revision(expected), initialization == 1
	try.Check(decodeConfigJSON([]byte(sections), &record.ChangedSections))
	try.RejectIf(record.OperationID == "" || len(record.ChangedSections) == 0, platform.CodeIntegrityError, false, "配置提交回执不完整")
	return record, nil
}

func (s *ActiveStore) verifyCurrentConfig(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	_, err := s.loadCurrentConfig(ctx, op)
	return err
}

func readConfigDocument(root string, record configCommitRecord) (_ gen.SiteConfig, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!configPathID(record.SiteID) || !configPathID(record.RevisionID), platform.CodeIntegrityError, false, "配置对象路径标识不合法")
	raw, err := readConfigFile(configObjectPath(root, record.SiteID, record.RevisionID))
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "配置权威对象缺失")
	config := try.Value(decodeCommittedConfig(raw, record.Object))
	try.RejectIf(config.SiteId != record.SiteID, platform.CodeIntegrityError, false, "配置对象站点不一致")
	return config, nil
}

// decodeCommittedConfig 读取已落盘的配置修订：v1 文件在这里升级到当前格式（文件本身不改，hash 仍按原文校验）。
// 进行中操作的候选材料不走这里，保持与已存 hash 一致。
func decodeCommittedConfig(raw []byte, object gen.ObjectRef) (gen.SiteConfig, error) {
	config, err := decodeConfigDocument(raw, object)
	if err != nil {
		return config, err
	}
	var version struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if json.Unmarshal(raw, &version) == nil && version.SchemaVersion == 1 {
		config = migrateConfigV1(config)
	}
	return config, nil
}

// migrateConfigV1 把 v1 配置里仍是初始化默认值的首页背景（纯色 #0F172A、遮罩 0、浅色文字）换成跟随主题：
// v1 没有“跟随主题”，这组值就是从没改过的默认；v2 起保存的纯色背景按原样保留。
func migrateConfigV1(config gen.SiteConfig) gen.SiteConfig {
	background, err := config.Home.Background.AsHeroBackground0()
	if err != nil || background.Kind != "color" || !strings.EqualFold(background.Color, "#0F172A") || config.Home.OverlayPercent != 0 || config.Home.TextColor != gen.HomeConfigTextColorLight {
		return config
	}
	_ = config.Home.Background.FromHeroBackground3(gen.HeroBackground3{Kind: "theme"})
	return config
}

func decodeConfigDocument(raw []byte, object gen.ObjectRef) (_ gen.SiteConfig, caught error) {
	defer try.Return(&caught)
	try.RejectIf(object.Owner != "site-config" || object.MediaType != "application/json" || len(raw) != object.ByteSize || platform.HashBytes(raw) != object.Sha256, platform.CodeIntegrityError, false, "配置对象hash或大小不一致")
	var document configDocument
	try.Check(decodeConfigJSON(raw, &document))
	try.RejectIf(document.SchemaVersion != 1 && document.SchemaVersion != configSchemaVersion, platform.CodeIntegrityError, false, "配置文件schema版本不支持")
	configSchema.Do(func() {
		spec, err := gen.GetSwagger()
		if err != nil {
			configSchema.err = err
			return
		}
		configSchema.schema = spec.Components.Schemas["SiteConfig"].Value
	})
	try.RejectIf(configSchema.err != nil || configSchema.schema == nil, platform.CodeIntegrityError, false, "配置schema不可用")
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	try.RejectIf(decoder.Decode(&value) != nil, platform.CodeIntegrityError, false, "配置文件JSON不合法")
	try.RejectIf(configSchema.schema.VisitJSON(value["config"]) != nil, platform.CodeIntegrityError, false, "配置文件不符合权威schema")
	try.RejectIf(document.Config.Revision != object.Version || object.Version < 1 || !document.Config.Initialized, platform.CodeIntegrityError, false, "配置文件修订或初始化标记不合法")
	return document.Config, nil
}

func decodeConfigJSON(raw []byte, target any) error {
	if err := platform.DecodeJSON(raw, target); err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "配置持久JSON格式不合法")
	}
	return nil
}

func canonicalConfigJSON(value any) (_ []byte, caught error) {
	defer try.Return(&caught)
	raw, err := platform.CanonicalJSON(value)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "配置无法规范序列化")
	return raw, nil
}

func configPathID(id string) bool { return platform.ValidIdentifier(id) && id != "." && id != ".." }
func configObjectPath(root, siteID, revisionID string) string {
	return filepath.Join(root, "settings", siteID, revisionID+".json")
}

// writeConfigFile 通过逐段核对的目录句柄发布配置对象或替换head。
func writeConfigFile(path string, raw []byte, immutable bool) (caught error) {
	defer try.Return(&caught)
	root := try.Value(openConfigDirectory(filepath.Dir(path), true))
	defer root.Close()
	err := lifecycle.WritePrivateFile(root, filepath.Base(path), raw, immutable, maxConfigFileBytes)
	if err != nil {
		return configIOError(err, "写入配置文件失败")
	}
	return nil
}

// openConfigDirectory 从文件系统根目录取得能力句柄，逐段拒绝symlink、
// 特殊文件及非目录。持有已核对的目录句柄，后续IO不再解析绝对父路径。
func openConfigDirectory(path string, create bool) (_ *os.Root, caught error) {
	defer try.Return(&caught)
	root, err := lifecycle.OpenPrivateDirectory(path, create)
	if err != nil {
		return nil, configIOError(err, "配置目录不可读写")
	}
	return root, nil
}

func readConfigFile(path string) ([]byte, error) {
	root, err := openConfigDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, configIOError(err, "配置权威目录不可读")
	}
	defer root.Close()
	return readConfigRootFile(root, filepath.Base(path))
}

// O_NOFOLLOW拒绝末级链接，O_NONBLOCK防止正规文件在打开前被替成FIFO
// 后阻塞。打开前后核对同一正规文件，并以LimitReader限制并发增长。
func readConfigRootFile(root *os.Root, name string) (_ []byte, caught error) {
	defer try.Return(&caught)
	raw, err := lifecycle.ReadPrivateFile(root, name, maxConfigFileBytes)
	if err != nil {
		return nil, configIOError(err, "读取配置权威文件失败")
	}
	return raw, nil
}

func configIOError(err error, detail string) error {
	if stored, ok := err.(*platform.Error); ok {
		return stored
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "%s", detail)
}
