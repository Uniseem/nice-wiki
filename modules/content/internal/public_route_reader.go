package content

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type ReadPublicTreeInput struct{}
type ReadPublicTreeResult = gen.ReadPublicTreeResult
type ResolvePublicPathInput struct {
	Path string `json:"path"`
}
type ResolvePublicPathResult = gen.ResolvePublicPathResult

func ReadPublicTree(ctx context.Context, op platform.OperationContext, input ReadPublicTreeInput) (_ ReadPublicTreeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || !publicationValidationCaller(op.CallerService), platform.CodeForbidden, false, "公开树仅供已登记服务只读")
	runtime := try.Value(treeRuntimeFromContext(ctx))
	tx := try.Value(beginTreeRead(ctx, op, runtime))
	defer tx.Rollback()
	return readPublicRouteSnapshot(ctx, tx, op, runtime)
}
func readPublicRouteSnapshot(ctx context.Context, tx *sql.Tx, op platform.OperationContext, runtime TreeRuntime) (_ ReadPublicTreeResult, caught error) {
	defer try.Return(&caught)
	revision, documents := try.Pair(readTreeSnapshot(ctx, tx, op, runtime))
	paths := try.Value(canonicalDocumentPaths(documents))
	byID := map[string]string{}
	for path, id := range paths {
		byID[id] = path
	}
	visible := map[string]bool{}
	metadata := map[string]gen.DocumentMetadata{}
	for _, document := range documents {
		metadata[document.DocumentId] = document
		if document.State != "published" || document.PublishedReference == nil {
			continue
		}
		checked := try.Value(validatePublicationRef(ctx, tx, op, true, document, *document.PublishedReference))
		if checked.Visible && checked.MatchesCurrent {
			visible[document.DocumentId] = true
		}
	}
	nodes := make([]gen.PublicTreeNode, 0, len(visible))
	for _, document := range treePreorder(documents, false) {
		if !visible[document.DocumentId] {
			continue
		}
		path, ok := byID[document.DocumentId]
		try.RejectIf(!ok || document.PathSegment == nil, platform.CodeIntegrityError, false, "公开文档缺少完整规范路径")
		try.RejectIf(document.LastPublishedAt == nil, platform.CodeIntegrityError, false, "公开文档缺少发布时间")
		parent := document.ParentId
		for parent != nil && !visible[*parent] {
			ancestor, ok := metadata[*parent]
			try.RejectIf(!ok, platform.CodeIntegrityError, false, "公开导航缺少祖先")
			parent = ancestor.ParentId
		}
		nodes = append(nodes, gen.PublicTreeNode{DocumentId: document.DocumentId, ParentId: parent, Title: document.Title, PathSegment: *document.PathSegment, OrderKey: document.OrderKey, Reference: *document.PublishedReference, VisibilityRevision: document.VisibilityRevision, CanonicalPath: path, LastPublishedAt: *document.LastPublishedAt, SeoDescription: document.SeoDescription})
	}
	return ReadPublicTreeResult{Nodes: nodes, TreeRevision: int(revision)}, nil
}
func ResolvePublicPath(ctx context.Context, op platform.OperationContext, input ResolvePublicPathInput) (result ResolvePublicPathResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || !publicationValidationCaller(op.CallerService), platform.CodeForbidden, false, "公开路径仅供已登记服务只读")
	try.RejectIf(!strings.HasPrefix(input.Path, "/") || input.Path == "/" || len(input.Path) > 2048, platform.CodeValidation, false, "公开路径不符合规范")
	for _, segment := range strings.Split(input.Path[1:], "/") {
		try.RejectIf(!pathSegmentPattern.MatchString(segment), platform.CodeValidation, false, "公开路径包含非规范段")
	}
	runtime := try.Value(treeRuntimeFromContext(ctx))
	tx := try.Value(beginTreeRead(ctx, op, runtime))
	defer tx.Rollback()
	tree := try.Value(readPublicRouteSnapshot(ctx, tx, op, runtime))
	result = ResolvePublicPathResult{State: "not_found", RouteRevision: tree.TreeRevision}
	current := map[string]gen.PublicTreeNode{}
	for _, node := range tree.Nodes {
		current[node.DocumentId] = node
		if node.CanonicalPath == input.Path {
			id, path, ref := node.DocumentId, node.CanonicalPath, node.Reference
			result.State = "found"
			result.DocumentId = &id
			result.Reference = &ref
			result.CanonicalPath = &path
			return result, nil
		}
	}
	var manifest int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM redirect_manifest_heads WHERE site_id=?`, op.Actor.SiteID).Scan(&manifest)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	try.Replace(err, contentStorageError)
	var state, documentID, epoch string
	var target sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT status,document_id,target_document_id,data_epoch FROM redirect_manifest_entries WHERE site_id=? AND manifest_revision=? AND old_path=?`, op.Actor.SiteID, manifest, input.Path).Scan(&state, &documentID, &target, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	try.Replace(err, contentStorageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "旧路径决定不是当前代次")
	// 删除时记下的“已删除”：文档后来恢复并重新发布到了别的路径，旧地址就跳过去，不再报已删除。
	if node, ok := current[documentID]; ok && state == "gone" && node.CanonicalPath != input.Path {
		state = "redirect"
	}
	if state == "gone" {
		result.State = "gone"
		return result, nil
	}
	try.RejectIf(state != "redirect", platform.CodeIntegrityError, false, "旧路径决定状态损坏")
	if target.Valid {
		documentID = target.String
	}
	node, ok := current[documentID]
	if !ok {
		result.State = "gone"
		return result, nil
	}
	try.RejectIf(node.CanonicalPath == input.Path, platform.CodeIntegrityError, false, "旧路径决定存在自环")
	id, path := node.DocumentId, node.CanonicalPath
	result.State = "redirect"
	result.DocumentId = &id
	result.CanonicalPath = &path
	return result, nil
}

type ValidatePublicationsInput = gen.ValidatePublicationsInput
type ValidatePublicationsResult = gen.ValidatePublicationsResult

type storedPublication struct {
	documentID              Identifier
	draftRevisionID         Identifier
	contentHash             Hash
	schemaVersion, revision int
	visibility              int
	dataEpoch               Identifier
	metadata                *gen.DocumentMetadata
}

// ValidatePublications在一个只读快照里判断精确引用是否仍是当前公开版本。
func ValidatePublications(ctx context.Context, op platform.OperationContext, input ValidatePublicationsInput) (_ ValidatePublicationsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || !publicationValidationCaller(op.CallerService), platform.CodeForbidden, false, "发布可见性仅允许已登记的纯服务读取")
	runtime, err := treeRuntimeFromContext(ctx)
	try.Map(err, publicationDependency)
	try.Map(runtime.Reference.Store.checkRevisionScope(ctx, op), publicationDependency)
	tx, err := runtime.Reference.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	ids := make([]Identifier, 0, len(input.Refs))
	for _, ref := range input.Refs {
		ids = append(ids, ref.DocumentId)
	}
	index, err := readDocuments(ctx, tx, op, runtime, ids)
	try.Map(err, publicationDependency)
	validations := make([]gen.PublicationValidation, 0, len(input.Refs))
	for _, ref := range input.Refs {
		document, found := index[ref.DocumentId]
		item := try.Value(validatePublicationRef(ctx, tx, op, found, document, ref))
		validations = append(validations, item)
	}
	return ValidatePublicationsResult{Validations: validations}, nil
}

func publicationValidationCaller(service string) bool {
	switch service {
	case "public-site", "knowledge", "qa", "localization", "site-config", "memory":
		return true
	default:
		return false
	}
}

func publicationDependency(err error) error {
	var problem *platform.Error
	if errors.As(err, &problem) && problem.Code == platform.CodeForbidden {
		return err
	}
	if errors.As(err, &problem) && problem.Code == platform.CodeDependencyUnavailable {
		return err
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "发布可见性权威不可用")
}

func validatePublicationRef(ctx context.Context, tx *sql.Tx, op platform.OperationContext, found bool, document gen.DocumentMetadata, ref gen.PublishedRevisionRef) (result gen.PublicationValidation, caught error) {
	defer try.Return(&caught)
	result = gen.PublicationValidation{Reference: ref, Visible: false, MatchesCurrent: false}
	if !found {
		return result, nil
	}
	result.VisibilityRevision = document.VisibilityRevision
	if document.State != gen.DocumentMetadataStatePublished || document.PublishedReference == nil {
		return result, nil
	}
	current := *document.PublishedReference
	try.RejectIf(current.DocumentId != document.DocumentId || current.DataEpoch != op.DataEpoch, platform.CodeDependencyUnavailable, true, "当前发布引用与打开代次不一致")
	stored, ok := try.Pair(readPublicationSnapshot(ctx, tx, op, current.PublishedRevisionId))
	try.RejectIf(!ok || stored.documentID != current.DocumentId || stored.draftRevisionID == "" || stored.contentHash != current.ContentHash || stored.schemaVersion != current.SchemaVersion || stored.revision != current.Revision || stored.visibility != document.VisibilityRevision || stored.dataEpoch != current.DataEpoch, platform.CodeDependencyUnavailable, true, "当前发布快照与元数据不一致")
	matches := current.PublishedRevisionId == ref.PublishedRevisionId && current.Revision == ref.Revision && current.ContentHash == ref.ContentHash && current.SchemaVersion == ref.SchemaVersion && current.DataEpoch == ref.DataEpoch && current.DocumentId == ref.DocumentId
	result.Visible = matches
	result.MatchesCurrent = matches
	result.CurrentRevision = current.Revision
	return result, nil
}

func readPublicationSnapshot(ctx context.Context, tx *sql.Tx, op platform.OperationContext, publishedRevisionID Identifier) (storedPublication, bool, error) {
	var stored storedPublication
	var metadataRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT document_id,draft_revision_id,content_hash,schema_version,revision,visibility_revision,data_epoch,metadata_json FROM publication_snapshots WHERE site_id=? AND published_revision_id=?`, op.Actor.SiteID, publishedRevisionID).Scan(&stored.documentID, &stored.draftRevisionID, &stored.contentHash, &stored.schemaVersion, &stored.revision, &stored.visibility, &stored.dataEpoch, &metadataRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return storedPublication{}, false, nil
	}
	if err != nil {
		return storedPublication{}, false, contentStorageError()
	}
	if metadataRaw != nil {
		var metadata gen.DocumentMetadata
		if decodeStorageJSON(metadataRaw, &metadata) != nil {
			return storedPublication{}, true, platform.NewError(platform.CodeIntegrityError, false, "发布元数据快照损坏")
		}
		reference := metadata.PublishedReference
		if metadata.SiteId != op.Actor.SiteID || metadata.DocumentId != stored.documentID || reference == nil || reference.PublishedRevisionId != publishedRevisionID || reference.ContentHash != stored.contentHash || reference.SchemaVersion != stored.schemaVersion || reference.Revision != stored.revision || reference.DataEpoch != stored.dataEpoch {
			return storedPublication{}, true, platform.NewError(platform.CodeIntegrityError, false, "发布元数据快照与发布引用不一致")
		}
		stored.metadata = &metadata
	}
	return stored, true, nil
}

type ReadPublishedRevisionInput struct {
	DocumentId          Identifier  `json:"documentId"`
	PublishedRevisionId *Identifier `json:"publishedRevisionId"`
}

type ReadPublishedRevisionResult = gen.ReadPublishedRevisionResult

// ReadPublishedRevision只返回当前仍公开的精确正文，不提供已撤回历史。
func ReadPublishedRevision(ctx context.Context, op platform.OperationContext, input ReadPublishedRevisionInput) (_ ReadPublishedRevisionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || !publishedRevisionCaller(op.CallerService), platform.CodeNotFound, false, "公开正文不存在")
	runtime, err := treeRuntimeFromContext(ctx)
	try.Map(err, publicationReadError)
	try.Map(runtime.Reference.Store.checkRevisionScope(ctx, op), publicationReadError)
	tx, err := runtime.Reference.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	current, stored, err := loadVisiblePublication(ctx, tx, op, runtime, input.DocumentId)
	tx.Rollback()
	try.Check(err)
	try.RejectIf(input.PublishedRevisionId != nil && *input.PublishedRevisionId != current.PublishedReference.PublishedRevisionId, platform.CodeNotFound, false, "请求的发布修订不是当前公开版本")
	checked, err := ValidatePublications(ctx, op, ValidatePublicationsInput{Refs: []gen.PublishedRevisionRef{*current.PublishedReference}})
	try.Map(err, publicationReadError)
	try.RejectIf(len(checked.Validations) != 1 || !checked.Validations[0].Visible || !checked.Validations[0].MatchesCurrent, platform.CodeNotFound, false, "公开正文不存在")
	files := runtime.Reference.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	body := try.Value(ReadRevisionBody(WithRevisionFileStore(ctx, files), op, ReadRevisionBodyInput{DocumentID: input.DocumentId, RevisionID: stored.draftRevisionID, ExpectedHash: &current.PublishedReference.ContentHash}))
	confirm, err := runtime.Reference.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	again, againStored, err := loadVisiblePublication(ctx, confirm, op, runtime, input.DocumentId)
	confirm.Rollback()
	if err != nil {
		var problem *platform.Error
		try.RejectIf(errors.As(err, &problem) && problem.Code == platform.CodeNotFound, platform.CodeStaleResult, false, "公开正文在读取期间已变化")
		return ReadPublishedRevisionResult{}, err
	}
	try.RejectIf(again.PublishedReference.PublishedRevisionId != current.PublishedReference.PublishedRevisionId || again.VisibilityRevision != current.VisibilityRevision || again.PublishedReference.ContentHash != current.PublishedReference.ContentHash || againStored.draftRevisionID != stored.draftRevisionID, platform.CodeStaleResult, false, "公开正文在读取期间已变化")
	return ReadPublishedRevisionResult{Metadata: again, Reference: *again.PublishedReference, Body: body.Body, VisibilityRevision: again.VisibilityRevision}, nil
}

func publishedRevisionCaller(service string) bool {
	switch service {
	case "public-site", "knowledge", "qa", "localization", "memory":
		return true
	default:
		return false
	}
}

func publicationReadError(err error) error {
	var problem *platform.Error
	if errors.As(err, &problem) {
		switch problem.Code {
		case platform.CodeNotFound, platform.CodeStaleResult, platform.CodeIntegrityError, platform.CodeDependencyUnavailable:
			return err
		case platform.CodeForbidden:
			return platform.NewError(platform.CodeNotFound, false, "公开正文不存在")
		}
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "公开正文权威不可用")
}

func loadVisiblePublication(ctx context.Context, tx *sql.Tx, op platform.OperationContext, runtime TreeRuntime, documentID Identifier) (_ gen.DocumentMetadata, _ storedPublication, caught error) {
	defer try.Return(&caught)
	documents, err := readDocuments(ctx, tx, op, runtime, []Identifier{documentID})
	try.Map(err, publicationReadError)
	if document, found := documents[documentID]; found {
		try.RejectIf(document.State != gen.DocumentMetadataStatePublished || document.PublishedReference == nil || document.PublishedReference.DocumentId != document.DocumentId, platform.CodeNotFound, false, "公开正文不存在")
		stored, ok := try.Pair(readPublicationSnapshot(ctx, tx, op, document.PublishedReference.PublishedRevisionId))
		try.RejectIf(!ok || stored.documentID != document.DocumentId || stored.contentHash != document.PublishedReference.ContentHash || stored.schemaVersion != document.PublishedReference.SchemaVersion || stored.revision != document.PublishedReference.Revision || stored.visibility != document.VisibilityRevision || stored.dataEpoch != document.PublishedReference.DataEpoch, platform.CodeDependencyUnavailable, true, "当前发布快照与元数据不一致")
		if stored.metadata != nil {
			try.RejectIf(stored.metadata.DocumentId != document.DocumentId || stored.metadata.PublishedReference == nil || *stored.metadata.PublishedReference != *document.PublishedReference, platform.CodeIntegrityError, false, "发布元数据快照与当前发布引用不一致")
			document.ShareImage = stored.metadata.ShareImage
		}
		return document, stored, nil
	}
	return gen.DocumentMetadata{}, storedPublication{}, platform.NewError(platform.CodeNotFound, false, "公开正文不存在")
}

type CreatePreviewGrantInput = gen.CreatePreviewGrantInput
type CreatePreviewGrantResult = gen.CreatePreviewGrantResult
type ValidatePreviewGrantInput = gen.ValidatePreviewGrantInput
type ValidatePreviewGrantResult = gen.ValidatePreviewGrantResult

// 预览授权只存在内存里：有效期不超过 30 分钟，进程重启后失效，管理员重新点预览即可。
type previewRecord struct {
	grant         gen.PreviewGrant
	tokenHash     [32]byte
	siteID, epoch Identifier
}

var previews = struct {
	sync.Mutex
	byID map[Identifier]previewRecord
}{byID: map[Identifier]previewRecord{}}

const previewLifetime = 30 * time.Minute

// CreatePreviewGrant 给当前管理员签发草稿预览授权；草稿必须是文档当前共享草稿。
func CreatePreviewGrant(ctx context.Context, op platform.OperationContext, input CreatePreviewGrantInput) (_ CreatePreviewGrantResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(draftRuntimeFromContext(ctx))
	try.Value(authorizeEditLock(ctx, op, runtime.Identity, "content.preview", "createPreviewGrant", input.DocumentId))
	_, draft := try.Pair(runtime.Store.readDraftSnapshot(ctx, op, input.DocumentId))
	try.RejectIf(draft.RevisionId != input.DraftRevisionId, platform.CodeVersionMismatch, false, "预览的草稿已不是当前草稿")
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	try.RejectIf(err != nil, platform.CodeInternal, false, "生成预览令牌失败")
	token := base64.RawURLEncoding.EncodeToString(raw)
	grant := gen.PreviewGrant{PreviewId: platform.NewIdentifier(), DocumentId: input.DocumentId, DraftRevisionId: input.DraftRevisionId,
		HolderAccountId: op.Actor.SubjectID, ExpiresAt: time.Now().UTC().Add(previewLifetime), Token: token}
	previews.Lock()
	defer previews.Unlock()
	now := time.Now()
	for id, record := range previews.byID {
		if record.grant.ExpiresAt.Before(now) {
			delete(previews.byID, id)
		}
	}
	previews.byID[grant.PreviewId] = previewRecord{grant: grant, tokenHash: sha256.Sum256([]byte(token)), siteID: op.Actor.SiteID, epoch: op.DataEpoch}
	return CreatePreviewGrantResult{Grant: grant}, nil
}

// ValidatePreviewGrant 每次渲染预览都重验：同一管理员、未过期、令牌一致、草稿仍是当前草稿。
func ValidatePreviewGrant(ctx context.Context, op platform.OperationContext, input ValidatePreviewGrantInput) (_ ValidatePreviewGrantResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(draftRuntimeFromContext(ctx))
	try.RejectIf(op.Actor.Kind != "admin" || input.AccountId != op.Actor.SubjectID, platform.CodeForbidden, false, "预览只对签发它的管理员有效")
	previews.Lock()
	record, found := previews.byID[input.PreviewId]
	previews.Unlock()
	digest := sha256.Sum256([]byte(input.Token))
	try.RejectIf(!found || subtle.ConstantTimeCompare(digest[:], record.tokenHash[:]) != 1 || record.grant.HolderAccountId != op.Actor.SubjectID ||
		record.siteID != op.Actor.SiteID || record.epoch != op.DataEpoch || time.Now().After(record.grant.ExpiresAt), platform.CodeNotFound, false, "预览不存在或已过期")
	metadata, draft := try.Pair(runtime.Store.readDraftSnapshot(ctx, op, record.grant.DocumentId))
	try.RejectIf(draft.RevisionId != record.grant.DraftRevisionId, platform.CodeStaleResult, false, "草稿已更新，请重新预览")
	files := runtime.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	body := try.Value(ReadRevisionBody(WithRevisionFileStore(ctx, files), op, ReadRevisionBodyInput{DocumentID: record.grant.DocumentId, RevisionID: draft.RevisionId, ExpectedHash: &draft.BodyHash}))
	return ValidatePreviewGrantResult{Body: body.Body, Metadata: metadata}, nil
}
