package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
	"time"
)

type PageRequest struct {
	Limit  int     `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}
type ReadTranslationUnitsInput struct {
	TranslationId string      `json:"translationId"`
	Page          PageRequest `json:"page"`
}
type AdminTranslationUnit struct {
	UnitId      string `json:"unitId"`
	BlockId     string `json:"blockId"`
	Source      string `json:"source"`
	Target      string `json:"target"`
	Origin      string `json:"origin"`
	Protected   bool   `json:"protected"`
	NeedsReview bool   `json:"needsReview"`
}
type ReadTranslationUnitsResult struct {
	Units    []AdminTranslationUnit `json:"units"`
	PageInfo gen.PageInfo           `json:"pageInfo"`
}
type unitsCursor struct {
	Last      string `json:"last"`
	ExpiresAt int64  `json:"expiresAt"`
}

func ReadTranslationUnits(ctx context.Context, op OperationContext, input ReadTranslationUnitsInput) (_ ReadTranslationUnitsResult, caught error) {
	defer try.Return(&caught)
	try.Check(language.RequireAdministrator(op))
	limit := input.Page.Limit
	if limit == 0 {
		limit = 20
	}
	var object TranslationObject
	var glossary int
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		hasOutput := false
		var documentJSON string
		row := tx.QueryRowContext(ctx, `SELECT file_ref IS NOT NULL,publication_ref,target_language,generation,state
			FROM translation_manifests WHERE translation_id=? AND data_epoch=?`, input.TranslationId, op.DataEpoch)
		err := row.Scan(&hasOutput, &documentJSON, &object.Translation.TargetLanguage, &object.Translation.Generation, &object.Translation.State)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "译文不存在")
		try.Map(err, language.StorageError)
		if hasOutput {
			object, err = ReadObject(ctx, tx, op, input.TranslationId)
			try.Check(err)
		} else if json.Unmarshal([]byte(documentJSON), &object.Translation.Document) != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "译文来源索引损坏")
		}
		return language.StorageError(tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&glossary))
	})
	try.Check(err)
	source, err := localizationruntime.FetchCurrentPublishedSnapshot(ctx, op, object.Translation.Document.DocumentId)
	try.Check(err)
	split, err := SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: source.Reference, Source: string(source.Body), TargetLanguage: object.Translation.TargetLanguage})
	try.Check(err)
	binding := struct {
		Site, Subject, Session, Epoch, Translation, Target string
		SessionRevision, PermissionRevision                int64
		Source                                             gen.PublishedRevisionRef
		Generation, Glossary, Limit                        int
	}{op.Actor.SiteID, op.Actor.SubjectID, op.Actor.SessionID, op.DataEpoch, input.TranslationId, object.Translation.TargetLanguage, op.Actor.SessionRevision, op.Actor.PermissionRevision, source.Reference, object.Translation.Generation, glossary, limit}
	bindingBytes, _ := platform.CanonicalJSON(binding)
	scope := "localization.units.v1:" + platform.HashBytes(bindingBytes)
	key, err := localizationruntime.CursorKey()
	try.Check(err)
	cursor := unitsCursor{ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Unix()}
	start := 0
	if input.Page.Cursor != nil {
		raw, verifyErr := serviceauth.VerifyCursor(key, scope, *input.Page.Cursor)
		try.RejectIf(verifyErr != nil || json.Unmarshal(raw, &cursor) != nil || cursor.ExpiresAt <= time.Now().UTC().Unix(), platform.CodeStaleResult, false, "译文分页游标未知、过期或水位已变化")
		found := false
		for i, u := range split.Units {
			if u.UnitId == cursor.Last {
				start = i + 1
				found = true
				break
			}
		}
		try.RejectIf(!found, platform.CodeStaleResult, false, "译文分页位置已不属于固定源树")
	}
	current := map[string]gen.TranslationUnit{}
	wholeProtected := map[string]bool{}
	rowProtected := map[string]bool{}
	for _, u := range object.Units {
		current[u.UnitId] = u
		if u.Protected || u.Origin == "human" {
			parent := u.UnitId
			if u.ParentBlockId != nil {
				parent = *u.ParentBlockId
			}
			if parent == u.UnitId {
				wholeProtected[parent] = true
			} else {
				rowProtected[parent] = true
			}
		}
	}
	result := ReadTranslationUnitsResult{Units: []AdminTranslationUnit{}}
	stop := start + limit
	if stop > len(split.Units) {
		stop = len(split.Units)
	}
	for _, candidate := range split.Units[start:stop] {
		view := AdminTranslationUnit{UnitId: candidate.UnitId, BlockId: candidate.UnitId, Origin: "machine"}
		if candidate.ParentBlockId != nil {
			view.BlockId = *candidate.ParentBlockId
		}
		if candidate.SourceText != nil {
			view.Source = *candidate.SourceText
		}
		if wholeProtected[view.BlockId] || (candidate.UnitId == view.BlockId && rowProtected[view.BlockId]) {
			view.Protected = true
			view.NeedsReview = true
		}
		if stored, found := current[candidate.UnitId]; found {
			view.Origin = string(stored.Origin)
			view.Protected = stored.Protected
			view.NeedsReview = stored.Status == "review" || stored.SourceHash != candidate.SourceHash
			if stored.Status != "fallback" {
				view.Target = stored.TargetText
			}
			if stored.PreviousTargetText != nil {
				// 人工旧译套不进新原文时，给管理员看旧译作为重新对齐的起点。
				view.Target = *stored.PreviousTargetText
			}
		}
		result.Units = append(result.Units, view)
	}
	result.PageInfo.HasMore = stop < len(split.Units)
	if result.PageInfo.HasMore {
		cursor.Last = split.Units[stop-1].UnitId
		raw, _ := platform.CanonicalJSON(cursor)
		next := try.Value(serviceauth.SignCursor(key, scope, raw))
		result.PageInfo.NextCursor = &next
	}
	_, err = localizationruntime.CheckPublication(ctx, op, source.Reference, &source.VisibilityRevision)
	try.Check(err)
	err = language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var generation, g int
		var state string
		try.Map(tx.QueryRowContext(ctx, `SELECT generation,state FROM translation_manifests WHERE translation_id=?`, input.TranslationId).Scan(&generation, &state), language.StorageError)
		try.Map(tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&g), language.StorageError)
		try.RejectIf(generation != object.Translation.Generation || g != glossary || state != string(object.Translation.State), platform.CodeStaleResult, false, "译文分页期间目标或术语状态变化")
		return nil
	})
	try.Check(err)
	return result, nil
}
