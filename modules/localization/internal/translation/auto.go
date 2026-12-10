package translation

import (
	"context"
	"database/sql"
	"encoding/json"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

// AutoTranslate 先恢复排队译文，再按翻译档位为新发布修订安排首次翻译。
func AutoTranslate(ctx context.Context, op OperationContext) error {
	var languages, unfinished []string
	err := language.ReadData(ctx, op, func(tx *sql.Tx) error {
		var err error
		if languages, err = queryStrings(ctx, tx, `SELECT language_tag FROM languages WHERE enabled=1 AND default_language=0 AND data_epoch=? ORDER BY language_tag`, op.DataEpoch); err != nil {
			return err
		}
		unfinished, err = queryStrings(ctx, tx, `SELECT translation_id FROM translation_manifests WHERE state IN('queued','running') AND data_epoch=? ORDER BY updated_at`, op.DataEpoch)
		return err
	})
	if err != nil {
		return err
	}
	if len(unfinished) == 0 && len(languages) == 0 {
		return nil
	}
	// 先确认正文（content）和模型网关都能用了再开始或接着翻：进程刚重启时它们可能还在启动，
	// 模型配置和正文就绪后开始处理。
	if err := privatehttp.AwaitReady(ctx, "content"); err != nil {
		return err
	}
	if err := privatehttp.AwaitReady(ctx, "model-gateway"); err != nil {
		return err
	}
	tree, err := localizationruntime.ReadPublicTree(ctx, op)
	if err != nil {
		return err
	}
	route, err := localizationruntime.ResolvePlanTaskRoute(ctx, op, "localization.document")
	if err != nil || route.Concurrency == 0 {
		return nil
	}
	maximumRunningTranslations := min(route.Concurrency, 32)
	running := 0
	for _, id := range unfinished {
		if running >= maximumRunningTranslations {
			return nil
		}
		if _, busy := executing.Load(id); !busy {
			go ExecuteTranslation(context.Background(), executionOperation(op, id), id)
		}
		running++
	}
	if len(languages) == 0 || running >= maximumRunningTranslations {
		return nil
	}
	// 一篇文档建不了译文（例如正文结构切不出翻译单元）不挡其他文档；第一个错误留给恢复循环记日志。
	var firstErr error
	for _, document := range tree.Documents {
		for _, tag := range languages {
			if running >= maximumRunningTranslations {
				return firstErr
			}
			due, err := firstAttempt(ctx, op, document.DocumentID, document.Reference.PublishedRevisionId, tag)
			if err != nil {
				return err
			}
			if !due {
				continue
			}
			key := "auto." + platform.HashBytes([]byte(tag+":"+document.Reference.PublishedRevisionId))
			reported, err := maintenance.HasFault(ctx, op, "localization", "schedule-translation", key)
			if err != nil {
				return err
			}
			if reported {
				continue
			}
			if _, err := createTranslation(ctx, op, gen.CreateTranslationInput{Document: document.Reference, TargetLanguage: tag, IdempotencyKey: key}); err != nil {
				fault := maintenance.FromError("localization", "schedule-translation", key, err)
				fault.Details, _ = json.Marshal(map[string]any{"document": document.Reference, "targetLanguage": tag})
				maintenance.Report(op, fault)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			running++
		}
	}
	return firstErr
}

// firstAttempt 只为新发布修订建立一次自动翻译；失败任务由维护信箱处理。
func firstAttempt(ctx context.Context, op OperationContext, documentID, revisionID, tag string) (bool, error) {
	var exists bool
	err := language.ReadData(ctx, op, func(tx *sql.Tx) error {
		return language.StorageError(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM translation_manifests
			WHERE target_language=? AND data_epoch=?
			AND json_extract(publication_ref,'$.documentId')=? AND json_extract(publication_ref,'$.publishedRevisionId')=?)`,
			tag, op.DataEpoch, documentID, revisionID).Scan(&exists))
	})
	return !exists, err
}

func queryStrings(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, language.StorageError(err)
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, language.StorageError(err)
		}
		values = append(values, value)
	}
	return values, language.StorageError(rows.Err())
}
