package media

import (
	"context"
	"strings"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type AssetGroup struct {
	GroupID    string `json:"groupId"`
	Name       string `json:"name"`
	AssetCount int64  `json:"assetCount"`
}
type ListAssetGroupsInput struct{}
type ListAssetGroupsResult struct {
	Groups []AssetGroup `json:"groups"`
}
type CreateAssetGroupInput struct {
	Name string `json:"name"`
}
type CreateAssetGroupResult struct {
	Group AssetGroup `json:"group"`
}
type DeleteAssetGroupInput struct {
	GroupID string `json:"groupId"`
}
type DeleteAssetGroupResult struct {
	Deleted bool `json:"deleted"`
}
type SetAssetGroupInput struct {
	AssetID string `json:"assetId"`
	GroupID string `json:"groupId"`
}
type SetAssetGroupResult struct {
	Updated bool `json:"updated"`
}

func ListAssetGroups(ctx context.Context, op OperationContext, input ListAssetGroupsInput) (ListAssetGroupsResult, error) {
	result := ListAssetGroupsResult{Groups: []AssetGroup{}}
	s, err := assetListingStore(op)
	if err != nil {
		return result, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.group_id,g.name,(SELECT COUNT(*) FROM assets a WHERE a.site_id=g.site_id AND a.state<>'deleted' AND json_extract(a.asset_json,'$.groupId')=g.group_id) FROM asset_groups g WHERE g.site_id=? ORDER BY g.created_at,g.group_id LIMIT 200`, op.Actor.SiteID)
	if err != nil {
		return result, mapMediaDBError(err, "读取资源分组失败")
	}
	defer rows.Close()
	for rows.Next() {
		var g AssetGroup
		if err = rows.Scan(&g.GroupID, &g.Name, &g.AssetCount); err != nil {
			return result, mapMediaDBError(err, "读取分组失败")
		}
		result.Groups = append(result.Groups, g)
	}
	return result, mapMediaDBError(rows.Err(), "读取分组失败")
}

func CreateAssetGroup(ctx context.Context, op OperationContext, input CreateAssetGroupInput) (_ CreateAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	input.Name = strings.TrimSpace(input.Name)
	try.RejectIf(utf8.RuneCountInString(input.Name) < 1 || utf8.RuneCountInString(input.Name) > 100, platform.CodeValidation, false, "分组名称须为1至100字")
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始分组事务失败")
	defer tx.Rollback()
	var count int
	err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=?`, op.Actor.SiteID).Scan(&count)
	try.Detail(err, mapMediaDBError, "读取分组数量失败")
	try.RejectIf(count >= 200, platform.CodeBudgetExceeded, false, "最多200个资源分组")
	g := AssetGroup{GroupID: platform.NewIdentifier(), Name: input.Name}
	_, err = tx.ExecContext(work, `INSERT INTO asset_groups VALUES(?,?,?,?) ON CONFLICT(site_id,name) DO NOTHING`, g.GroupID, op.Actor.SiteID, g.Name, platform.Now())
	try.Detail(err, mapMediaDBError, "创建资源分组失败")
	err = tx.QueryRowContext(work, `SELECT group_id FROM asset_groups WHERE site_id=? AND name=?`, op.Actor.SiteID, g.Name).Scan(&g.GroupID)
	try.Detail(err, mapMediaDBError, "读取新分组失败")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交分组失败")
	return CreateAssetGroupResult{Group: g}, nil
}

func DeleteAssetGroup(ctx context.Context, op OperationContext, input DeleteAssetGroupInput) (_ DeleteAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始删除分组失败")
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE assets SET asset_json=json_remove(asset_json,'$.groupId') WHERE site_id=? AND json_extract(asset_json,'$.groupId')=?`, op.Actor.SiteID, input.GroupID)
	try.Detail(err, mapMediaDBError, "移出分组失败")
	_, err = tx.ExecContext(work, `DELETE FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID)
	try.Detail(err, mapMediaDBError, "删除分组失败")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交删除分组失败")
	return DeleteAssetGroupResult{Deleted: true}, nil
}

func SetAssetGroup(ctx context.Context, op OperationContext, input SetAssetGroupInput) (_ SetAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始移动资源失败")
	defer tx.Rollback()
	if input.GroupID != "" {
		var found int
		err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID).Scan(&found)
		try.Detail(err, mapMediaDBError, "读取目标分组失败")
		try.RejectIf(found == 0, platform.CodeNotFound, false, "目标分组不存在")
	}
	result, err := tx.ExecContext(work, `UPDATE assets SET asset_json=CASE WHEN ?='' THEN json_remove(asset_json,'$.groupId') ELSE json_set(asset_json,'$.groupId',?) END WHERE site_id=? AND asset_id=? AND state='ready'`, input.GroupID, input.GroupID, op.Actor.SiteID, input.AssetID)
	try.Detail(err, mapMediaDBError, "移动资源失败")
	changed, _ := result.RowsAffected()
	try.RejectIf(changed == 0, platform.CodeNotFound, false, "资源不存在或不可移动")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交移动资源失败")
	return SetAssetGroupResult{Updated: true}, nil
}
