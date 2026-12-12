package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	_ "modernc.org/sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	"nice-wiki/modules/knowledge/migrations"
)

// OpenRepository 只打开本域active；代次不匹配不重标旧库。由启动方完成恢复换目录。
func OpenRepository(ctx context.Context, dataRoot, site, epoch string) (_ *sql.DB, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataRoot) || site == "" || epoch == "", platform.CodeValidation, false, "索引目录或可信身份未建立")
	active := filepath.Join(dataRoot, "active")
	try.Map(os.MkdirAll(active, 0700), storageError)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(active, "knowledge.db")+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(3000)")
	try.Map(err, storageError)
	db.SetMaxOpenConns(1)
	closeFailure := func(err error) (*sql.DB, error) { _ = db.Close(); return nil, err }
	if err = db.PingContext(ctx); err != nil {
		return closeFailure(storageError(err))
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations(name TEXT PRIMARY KEY)`); err != nil {
		return closeFailure(storageError(err))
	}
	entries, err := migrations.Files.ReadDir(".")
	if err != nil {
		return closeFailure(storageError(err))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		var present int
		if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name=?`, entry.Name()).Scan(&present); err != nil {
			return closeFailure(storageError(err))
		}
		if present != 0 {
			continue
		}
		raw, err := migrations.Files.ReadFile(entry.Name())
		if err != nil {
			return closeFailure(storageError(err))
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return closeFailure(storageError(err))
		}
		if _, err = tx.ExecContext(ctx, string(raw)); err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations(name) VALUES(?)`, entry.Name())
		}
		if err != nil {
			_ = tx.Rollback()
			return closeFailure(storageError(err))
		}
		if err = tx.Commit(); err != nil {
			return closeFailure(storageError(err))
		}
	}
	if err = outbox.EnsureSchema(ctx, db); err != nil {
		return closeFailure(err)
	}
	if err = inbox.EnsureSchema(ctx, db); err != nil {
		return closeFailure(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO index_identity(singleton,site_id,data_epoch) VALUES(1,?,?) ON CONFLICT(singleton) DO NOTHING`, site, epoch); err != nil {
		return closeFailure(storageError(err))
	}
	var storedSite, storedEpoch string
	if err = db.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&storedSite, &storedEpoch); err != nil {
		return closeFailure(storageError(err))
	}
	if storedSite != site || storedEpoch != epoch {
		return closeFailure(platform.NewError(platform.CodeVersionMismatch, false, "索引存储代次或站点不匹配，需完成恢复装配"))
	}
	return db, nil
}

// BeginIndexWrite 在SQL事务前取得平台当前安全窗口；私有身份不可从请求覆盖。
func BeginIndexWrite(ctx context.Context, op OperationContext) (_ context.Context, _ *sql.Tx, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	if view.DataEpoch != op.DataEpoch {
		cancel()
		return nil, nil, nil, platform.NewError(platform.CodeStaleResult, false, "索引写入代次已变化")
	}
	tx, err := runtime.DB.BeginTx(work, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, storageError(err)
	}
	var site, epoch string
	if err = tx.QueryRowContext(work, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&site, &epoch); err != nil {
		_ = tx.Rollback()
		cancel()
		return nil, nil, nil, storageError(err)
	}
	if site != op.Actor.SiteID || epoch != op.DataEpoch {
		_ = tx.Rollback()
		cancel()
		return nil, nil, nil, platform.NewError(platform.CodeStaleResult, false, "索引存储身份已变化")
	}
	return work, tx, cancel, nil
}

// ReadConfig 只读私有配置，不捏造未配置模型或空间。
func ReadConfig(ctx context.Context, tx *sql.Tx, op OperationContext) (_ gen.IndexConfig, caught error) {
	defer try.Return(&caught)
	var raw []byte
	var epoch string
	err := tx.QueryRowContext(ctx, `SELECT config_json,data_epoch FROM index_config WHERE site_id=?`, op.Actor.SiteID).Scan(&raw, &epoch)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "尚未配置入库模型与空间")
	try.Map(err, storageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeStaleResult, false, "索引配置代次已变化")
	var config gen.IndexConfig
	try.RejectIf(json.Unmarshal(raw, &config) != nil, platform.CodeIntegrityError, false, "索引配置损坏")
	return config, nil
}

func ReadOperationReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, function, key string, input any, result any) (_ bool, caught error) {
	defer try.Return(&caught)
	raw, err := platform.CanonicalJSON(input)
	try.Check(err)
	var hash string
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT input_hash,result_json FROM operation_receipts WHERE site_id=? AND data_epoch=? AND actor_id=? AND function_id=? AND idempotency_key=?`, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, function, key).Scan(&hash, &stored)
	if err == sql.ErrNoRows {
		return false, nil
	}
	try.Map(err, storageError)
	try.RejectIf(hash != platform.HashBytes(raw), platform.CodeConflict, false, "相同幂等键已绑定其他输入")
	try.RejectIf(json.Unmarshal(stored, result) != nil, platform.CodeIntegrityError, false, "索引原操作回执损坏")
	return true, nil
}
func SaveOperationReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, function, key string, input, result any) (caught error) {
	defer try.Return(&caught)
	raw, err := platform.CanonicalJSON(input)
	try.Check(err)
	stored, err := json.Marshal(result)
	try.Check(err)
	_, err = tx.ExecContext(ctx, `INSERT INTO operation_receipts(site_id,data_epoch,actor_id,function_id,idempotency_key,input_hash,result_json,created_at) VALUES(?,?,?,?,?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, function, key, platform.HashBytes(raw), stored, platform.Now())
	try.Map(err, storageError)
	return nil
}

// EnsureBuildDiskBudget 实施本域已确认10%低水位，只阻止新构建，不影响原结果复用。
func EnsureBuildDiskBudget(dataRoot string) (caught error) {
	defer try.Return(&caught)
	if os.Getenv("NW_DEV_NO_DISK_WATERMARK") != "" { // 只给磁盘本来就紧的开发机用
		return nil
	}
	try.RejectIf(!filepath.IsAbs(dataRoot), platform.CodeDependencyUnavailable, false, "索引私有目录尚未可信装配")
	available, total, err := lifecycle.ReadFilesystemSpace(dataRoot)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "索引磁盘水位暂不可读")
	try.RejectIf(total == 0 || available <= total/10, platform.CodeDependencyUnavailable, true, "索引磁盘余量低于构建安全水位，保留现有活动索引")
	return nil
}

type OperationContext = platform.OperationContext

type Runtime struct {
	DB                          *sql.DB
	DataRoot                    string
	Gateway                     *gen.ModelGatewayClient
	InferenceClient             platform.GatewayClient
	Memory                      *gen.MemoryClient
	Jobs                        *gen.JobsClient
	Media                       *gen.MediaClient
	BaseLanguage                string
	Validators                  map[string]func(json.RawMessage) error
	Content                     *gen.ContentClient
	ValidatePublicationResult   func(json.RawMessage) error
	WriteWindow                 platform.WriteWindowConfig
	MaximumEmbeddingInputTokens int
}
type runtimeKey struct{}

func NewIndexRuntime(runtime Runtime) (_ Runtime, caught error) {
	defer try.Return(&caught)
	validator := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "ContentValidatePublicationsResult"))
	runtime.ValidatePublicationResult = validator
	validators := try.Value(apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"MemoryResolveContextResult", "GatewayReadModelsResult", "GatewayReadProfilesResult", "GatewayReadTaskAssignmentsResult",
		"GatewayTokenizeTextResult", "GatewayQuoteCostResult", "GatewayResolveTaskRouteResult", "JobsReadJobResult",
		"JobsCreateJobResult", "JobsCancelJobResult", "JobsAcknowledgeEventResult", "ContentReadPublishedRevisionResult",
		"ContentReadPublicTreeResult", "MediaReadAssetResult", "PublicationChangedPayload", "PublicationWithdrawnPayload",
	))
	runtime.Validators = validators
	return runtime, nil
}
func WithIndexRuntime(ctx context.Context, runtime Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, runtime)
}
func RuntimeFromContext(ctx context.Context) (Runtime, error) {
	runtime, ok := ctx.Value(runtimeKey{}).(Runtime)
	if !ok || runtime.DB == nil {
		return Runtime{}, platform.NewError(platform.CodeDependencyUnavailable, false, "索引存储未装配")
	}
	return runtime, nil
}

type WriteStagingChunksInput struct {
	BuildID string      `json:"buildId"`
	Chunks  []gen.Chunk `json:"chunks"`
	LeaseID string      `json:"leaseId"`
}
type WriteStagingChunksResult struct {
	Written    int `json:"written"`
	Generation int `json:"generation"`
}

type BuildRecord struct {
	Build              gen.IndexBuild
	Language           string
	EmbeddingProfileID string
	LeaseID            string
	LeaseUntil         time.Time
	ManifestHash       string
}

// ReadBuildRecord 只在调用方同一事务内读取本域构建范围与不可变来源。
func ReadBuildRecord(ctx context.Context, tx *sql.Tx, op OperationContext, id string) (_ BuildRecord, caught error) {
	defer try.Return(&caught)
	var record BuildRecord
	var document, space []byte
	var site, epoch, leaseUntil string
	var state, failureCode string
	var cancelled int
	err := tx.QueryRowContext(ctx, `SELECT site_id,data_epoch,document_json,space_json,language,embedding_profile_id,state,generation,lease_id,lease_until,cancelled,completed_chunks,total_chunks,failure_code,manifest_hash FROM builds WHERE build_id=?`, id).Scan(&site, &epoch, &document, &space, &record.Language, &record.EmbeddingProfileID, &state, &record.Build.Generation, &record.LeaseID, &leaseUntil, &cancelled, &record.Build.CompletedChunks, &record.Build.TotalChunks, &failureCode, &record.ManifestHash)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "构建不存在")
	try.Map(err, storageError)
	try.RejectIf(site != op.Actor.SiteID, platform.CodeForbidden, false, "构建不属于当前站点")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeStaleResult, false, "构建不属于当前数据代次")
	try.RejectIf(json.Unmarshal(document, &record.Build.Document) != nil || json.Unmarshal(space, &record.Build.Space) != nil, platform.CodeIntegrityError, false, "构建不可变来源损坏")
	if failureCode != "" {
		record.Build.FailureCode = &failureCode
	}
	record.Build.BuildId = id
	record.Build.State = gen.IndexBuildState(state)
	try.RejectIf(record.Build.Document.DataEpoch != epoch, platform.CodeIntegrityError, false, "构建来源代次不一致")
	if leaseUntil != "" {
		record.LeaseUntil, err = platform.ParseTimestamp(leaseUntil)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "构建租约时间损坏")
	}
	if cancelled != 0 {
		record.Build.State = gen.IndexBuildState("cancelled")
	}
	return record, nil
}

// BeginBuildWrite 使用平台写窗口，且截止不晚于本次持久构建租约。
func BeginBuildWrite(ctx context.Context, op OperationContext, buildID, leaseID string) (_ context.Context, _ *sql.Tx, _ BuildRecord, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, false, "索引写窗口未装配")
	work, view, cancelWindow := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	fail := func(err error) (context.Context, *sql.Tx, BuildRecord, context.CancelFunc, error) {
		cancelWindow()
		return nil, nil, BuildRecord{}, nil, err
	}
	if view.DataEpoch != op.DataEpoch {
		return fail(platform.NewError(platform.CodeStaleResult, false, "索引写入代次已变化"))
	}
	var untilRaw string
	if err := runtime.DB.QueryRowContext(work, `SELECT lease_until FROM builds WHERE build_id=? AND site_id=? AND data_epoch=? AND lease_id=?`, buildID, op.Actor.SiteID, op.DataEpoch, leaseID).Scan(&untilRaw); err != nil {
		return fail(platform.NewError(platform.CodeStaleResult, false, "构建租约不存在"))
	}
	until, err := platform.ParseTimestamp(untilRaw)
	if err != nil || !until.After(time.Now()) {
		return fail(platform.NewError(platform.CodeStaleResult, false, "构建租约已失效"))
	}
	work, cancelLease := context.WithDeadline(work, until)
	previousCancel := cancelWindow
	cancelWindow = func() { cancelLease(); previousCancel() }
	tx, err := runtime.DB.BeginTx(work, nil)
	if err != nil {
		return fail(storageError(err))
	}
	record, err := ReadBuildRecord(work, tx, op, buildID)
	if err != nil {
		_ = tx.Rollback()
		return fail(err)
	}
	switch string(record.Build.State) {
	case "queued", "fetching", "extracting", "chunking", "embedding", "validating":
	default:
		_ = tx.Rollback()
		return fail(platform.NewError(platform.CodeStaleResult, false, "构建已失去写入资格"))
	}
	if record.LeaseID != leaseID || !record.LeaseUntil.After(time.Now()) {
		_ = tx.Rollback()
		return fail(platform.NewError(platform.CodeStaleResult, false, "构建租约已失效"))
	}
	return work, tx, record, cancelWindow, nil
}

// WriteStagingChunks 在一个事务保存至多 256 块；重放必须与原完整块一致。
func WriteStagingChunks(ctx context.Context, op OperationContext, input WriteStagingChunksInput) (_ WriteStagingChunksResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(input.Chunks) > 256, platform.CodeValidation, false, "分块批次超过上限")
	work, tx, record, cancel, err := BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	result := WriteStagingChunksResult{Generation: record.Build.Generation}
	for _, chunk := range input.Chunks {
		try.RejectIf(chunk.Document != record.Build.Document || chunk.Block.Document != chunk.Document || platform.HashBytes([]byte(chunk.Text)) != chunk.ChunkHash || len(chunk.SourceOffsets) != len(chunk.Text), platform.CodeIntegrityError, false, "分块来源或正文摘要不匹配")
		raw, err := platform.CanonicalJSON(chunk)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "分块无法编码")
		var previous []byte
		err = tx.QueryRowContext(work, `SELECT chunk_json FROM chunks WHERE build_id=? AND chunk_id=?`, input.BuildID, chunk.ChunkId).Scan(&previous)
		if err == nil {
			try.RejectIf(string(previous) != string(raw), platform.CodeIntegrityError, false, "同分块标识对应不同内容")
			continue
		}
		if err != sql.ErrNoRows {
			return WriteStagingChunksResult{}, storageError(err)
		}
		_, err = tx.ExecContext(work, `INSERT INTO chunks(build_id,chunk_id,chunk_hash,chunk_json,ordinal) VALUES(?,?,?,?,?)`, input.BuildID, chunk.ChunkId, chunk.ChunkHash, raw, chunk.Ordinal)
		try.Map(err, storageError)
		result.Written++
	}
	if _, err := tx.ExecContext(work, `UPDATE builds SET total_chunks=(SELECT COUNT(*) FROM chunks WHERE build_id=?) WHERE build_id=?`, input.BuildID, input.BuildID); err != nil {
		return WriteStagingChunksResult{}, storageError(err)
	}
	try.Map(tx.Commit(), storageError)
	return result, nil
}

func storageError(err error) error {
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "索引存储操作失败")
}

// ReadChunks 从同一事务读取完整确定性分块，不输出部分损坏的索引。
func ReadChunks(ctx context.Context, tx *sql.Tx, buildID string) (_ []gen.Chunk, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT chunk_id,chunk_hash,chunk_json FROM chunks WHERE build_id=? ORDER BY ordinal`, buildID)
	try.Map(err, storageError)
	defer rows.Close()
	result := make([]gen.Chunk, 0)
	for rows.Next() {
		var id, hash string
		var raw []byte
		var chunk gen.Chunk
		try.Map(rows.Scan(&id, &hash, &raw), storageError)
		try.RejectIf(json.Unmarshal(raw, &chunk) != nil || chunk.ChunkId != id || chunk.ChunkHash != hash || platform.HashBytes([]byte(chunk.Text)) != hash || len(chunk.SourceOffsets) != len(chunk.Text), platform.CodeIntegrityError, false, "持久分块损坏")
		result = append(result, chunk)
	}
	try.Map(rows.Err(), storageError)
	return result, nil
}

// GenerationEntry 是完整派生记录；只有词项与向量都存在才可用于激活。
type GenerationEntry struct {
	Chunk      gen.Chunk      `json:"chunk"`
	Terms      map[string]int `json:"terms"`
	Length     int            `json:"length"`
	Vector     []float64      `json:"vector"`
	VectorHash string         `json:"vectorHash"`
}

// ReadGeneration 在固定事务内核对各块对应的词项、空间及向量哈希。
func ReadGeneration(ctx context.Context, tx *sql.Tx, record BuildRecord) (_ []GenerationEntry, _ string, caught error) {
	defer try.Return(&caught)
	chunks := try.Value(ReadChunks(ctx, tx, record.Build.BuildId))
	try.RejectIf(len(chunks) != record.Build.TotalChunks, platform.CodeIntegrityError, false, "构建分块总数不一致")
	var termsCount, vectorsCount int
	try.Map(tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM terms WHERE build_id=?),(SELECT COUNT(*) FROM vectors WHERE build_id=?)`, record.Build.BuildId, record.Build.BuildId).Scan(&termsCount, &vectorsCount), storageError)
	try.RejectIf(termsCount != len(chunks) || vectorsCount != len(chunks), platform.CodeIntegrityError, false, "构建词项或向量数量不一致")
	entries := make([]GenerationEntry, 0, len(chunks))
	for _, chunk := range chunks {
		var termsRaw, vectorRaw, spaceRaw []byte
		var language, tokenizer, chunkHash, vectorHash string
		var length int
		err := tx.QueryRowContext(ctx, `SELECT t.language,t.tokenizer_version,t.terms_json,t.length,v.chunk_hash,v.space_json,v.vector_json,v.vector_hash FROM terms t JOIN vectors v ON t.build_id=v.build_id AND t.chunk_id=v.chunk_id WHERE t.build_id=? AND t.chunk_id=?`, record.Build.BuildId, chunk.ChunkId).Scan(&language, &tokenizer, &termsRaw, &length, &chunkHash, &spaceRaw, &vectorRaw, &vectorHash)
		if err != nil {
			try.RejectIf(err == sql.ErrNoRows, platform.CodeIntegrityError, false, "构建缺少词项或向量")
			return nil, "", storageError(err)
		}
		var terms map[string]int
		var space gen.EmbeddingSpace
		try.RejectIf(language != record.Language || tokenizer != TokenizerVersion || chunkHash != chunk.ChunkHash || chunk.Document != record.Build.Document || json.Unmarshal(spaceRaw, &space) != nil || space != record.Build.Space || json.Unmarshal(termsRaw, &terms) != nil, platform.CodeIntegrityError, false, "派生索引来源或空间不一致")
		count := 0
		for _, frequency := range terms {
			try.RejectIf(frequency <= 0, platform.CodeIntegrityError, false, "词项频率不合法")
			count += frequency
		}
		try.RejectIf(count != length, platform.CodeIntegrityError, false, "词项长度不一致")
		expected := make(map[string]int)
		for _, term := range TokenizeText(RetrievalText(chunk)) {
			expected[term]++
		}
		expectedRaw, _ := platform.CanonicalJSON(expected)
		actualRaw, _ := platform.CanonicalJSON(terms)
		try.RejectIf(string(expectedRaw) != string(actualRaw), platform.CodeIntegrityError, false, "词项与源分块不一致")
		vector, err := DecodeVector(vectorRaw, vectorHash, space.Dimensions)
		try.Check(err)
		entries = append(entries, GenerationEntry{Chunk: chunk, Terms: terms, Length: length, Vector: vector, VectorHash: vectorHash})
	}
	raw, err := platform.CanonicalJSON(entries)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "索引清单无法编码")
	return entries, platform.HashBytes(raw), nil
}

type ModelDeclaration struct {
	ModelID            string              `json:"modelId"`
	ModelVersion       string              `json:"providerModelVersion"`
	ModelSnapshotHash  string              `json:"modelSnapshotHash,omitempty"`
	Capabilities       []string            `json:"capabilities"`
	MaximumInputTokens int                 `json:"maxInputTokens"`
	Enabled            bool                `json:"enabled"`
	EmbeddingSpace     *gen.EmbeddingSpace `json:"embeddingSpace,omitempty"`
}
type ProfileDeclaration struct {
	Version     int64    `json:"version"`
	ProfileID   string   `json:"profileId"`
	CostClass   string   `json:"costClass"`
	Tier        string   `json:"tier"`
	Models      []string `json:"orderedModelIds"`
	Concurrency int      `json:"concurrency"`
}
type ModelCatalog struct {
	Models   []ModelDeclaration
	Profiles []ProfileDeclaration
}

// ReadModelCatalog 只读网关权威无密钥目录，配置、选项和构建共同使用，不计算spaceId。
func ReadModelCatalog(ctx context.Context, op OperationContext, runtime Runtime) (_ ModelCatalog, caught error) {
	defer try.Return(&caught)
	try.RejectIf(runtime.Gateway == nil || runtime.Validators["GatewayReadModelsResult"] == nil || runtime.Validators["GatewayReadProfilesResult"] == nil, platform.CodeDependencyUnavailable, false, "模型目录权威未装配")
	service := op
	service.CallerService = "knowledge"
	if service.CostClass == "" {
		service.CostClass = platform.CostClassBackground
	}
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
	modelsRaw, err := runtime.Gateway.ReadModels(work)
	try.Check(err)
	err = runtime.Validators["GatewayReadModelsResult"](modelsRaw)
	try.Check(err)
	profilesRaw, err := runtime.Gateway.ReadProfiles(work)
	try.Check(err)
	err = runtime.Validators["GatewayReadProfilesResult"](profilesRaw)
	try.Check(err)
	var models struct {
		Models []ModelDeclaration `json:"models"`
	}
	var profiles struct {
		Profiles []ProfileDeclaration `json:"profiles"`
	}
	try.RejectIf(json.Unmarshal(modelsRaw, &models) != nil || json.Unmarshal(profilesRaw, &profiles) != nil, platform.CodeDependencyUnavailable, false, "模型目录响应不可读")
	return ModelCatalog{Models: models.Models, Profiles: profiles.Profiles}, nil
}

// EmbeddingProfile 固定可信费用类别并要求完整空间，QA不能复用后台档位绕改费用。
func EmbeddingProfile(catalog ModelCatalog, profileID, costClass string, space gen.EmbeddingSpace) (ProfileDeclaration, ModelDeclaration, error) {
	for _, profile := range catalog.Profiles {
		if profileID != "" && profile.ProfileID != profileID {
			continue
		}
		if profile.CostClass != costClass || profile.Tier != "embedding" || len(profile.Models) == 0 {
			continue
		}
		for _, model := range catalog.Models {
			if model.ModelID == profile.Models[0] && model.Enabled && model.EmbeddingSpace != nil && *model.EmbeddingSpace == space {
				return profile, model, nil
			}
		}
	}
	return ProfileDeclaration{}, ModelDeclaration{}, platform.NewError(platform.CodeDependencyUnavailable, false, "当前费用类别未配置与索引完全相同的嵌入空间")
}

// TextProfile 选择可信费用类别下唯一档位的真实主模型，不复制网关覆盖或备用算法。
func TextProfile(catalog ModelCatalog, tier, costClass, capability string) (ProfileDeclaration, ModelDeclaration, error) {
	for _, profile := range catalog.Profiles {
		if profile.Tier != tier || profile.CostClass != costClass || len(profile.Models) == 0 {
			continue
		}
		for _, id := range profile.Models {
			for _, model := range catalog.Models {
				if model.ModelID == id && model.Enabled {
					for _, supported := range model.Capabilities {
						if supported == capability {
							return profile, model, nil
						}
					}
				}
			}
		}
	}
	return ProfileDeclaration{}, ModelDeclaration{}, platform.NewError(platform.CodeDependencyUnavailable, false, "本费用类别未配置所需文本模型档位")
}

type TaskAssignment struct {
	TaskID          string  `json:"taskId"`
	Tier            string  `json:"tier"`
	OverrideModelID *string `json:"overrideModelId,omitempty"`
	Version         int64   `json:"version"`
}
