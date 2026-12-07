package op

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
)

type overwriteTestDriver struct {
	listErrDriver
	files           map[string]*model.Object
	stagedNames     []string
	removedIDs      []string
	putErr          error
	rootErr         error
	failAfterRename bool
}

func (d *overwriteTestDriver) Config() driver.Config {
	return driver.Config{NoOverwriteUpload: true, NoCache: true}
}

func (d *overwriteTestDriver) GetRoot(ctx context.Context) (model.Obj, error) {
	if d.rootErr != nil {
		return nil, d.rootErr
	}
	return d.listErrDriver.GetRoot(ctx)
}

func (d *overwriteTestDriver) List(context.Context, model.Obj, model.ListArgs) ([]model.Obj, error) {
	var items []model.Obj
	for name, file := range d.files {
		// 模拟云端改名已成功，但目录列表尚未返回本次暂存对象。
		if name == "daily" || name == "daily.openlist_to_delete" {
			items = append(items, file)
		}
	}
	return items, nil
}

func (d *overwriteTestDriver) Rename(ctx context.Context, src model.Obj, name string) (model.Obj, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.files[name] != nil {
		return nil, errs.ObjectAlreadyExists
	}
	obj := &model.Object{ID: src.GetID(), Name: name, Size: src.GetSize()}
	delete(d.files, src.GetName())
	d.files[name] = obj
	if name != "daily" {
		d.stagedNames = append(d.stagedNames, name)
		if d.failAfterRename {
			d.rootErr = errors.New("读取父目录失败")
		}
	}
	return obj, nil
}

func (d *overwriteTestDriver) Put(_ context.Context, _ model.Obj, file model.FileStreamer, _ driver.UpdateProgress) (model.Obj, error) {
	if d.putErr != nil {
		return nil, d.putErr
	}
	obj := &model.Object{ID: "new", Name: file.GetName(), Size: file.GetSize()}
	d.files[obj.Name] = obj
	return obj, nil
}

func (d *overwriteTestDriver) Remove(_ context.Context, obj model.Obj) error {
	d.removedIDs = append(d.removedIDs, obj.GetID())
	delete(d.files, obj.GetName())
	return nil
}

func TestPutNoOverwrite(t *testing.T) {
	for _, tc := range []struct {
		name            string
		putErr          error
		failAfterRename bool
		skipRename      bool
	}{
		{name: "暂存名冲突和连续覆盖"},
		{name: "上传中断后恢复", putErr: context.Canceled},
		{name: "上传前失败后恢复", failAfterRename: true},
		{name: "跳过暂存", skipRename: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := &model.Object{ID: "legacy", Name: "daily.openlist_to_delete", Size: 5}
			old := &model.Object{ID: "old", Name: "daily", Size: 3}
			d := &overwriteTestDriver{
				listErrDriver:   listErrDriver{storage: model.Storage{MountPath: "/" + t.Name()}},
				files:           map[string]*model.Object{old.Name: old, legacy.Name: legacy},
				putErr:          tc.putErr,
				failAfterRename: tc.failAfterRename,
			}
			ctx := context.WithValue(context.Background(), conf.SkipHookKey, struct{}{})
			if tc.skipRename {
				ctx = context.WithValue(ctx, conf.SkipNoOverwriteKey, struct{}{})
			}
			upload := func(content string) error {
				file := &stream.FileStream{Obj: &model.Object{Name: "daily", Size: int64(len(content))}, Reader: strings.NewReader(content)}
				return Put(ctx, d, "/", file, nil)
			}
			wantErr := tc.putErr != nil || tc.failAfterRename
			if err := upload("new content"); (err != nil) != wantErr {
				t.Fatalf("覆盖写入返回 %v，预期有错误=%t", err, wantErr)
			}
			wantID := "new"
			if wantErr {
				wantID = old.ID
			}
			if current := d.files[old.Name]; current == nil || current.ID != wantID {
				t.Fatalf("正式文件应为 %q，实际为 %+v", wantID, current)
			}
			if d.files[legacy.Name] != legacy || len(d.files) != 2 {
				t.Fatalf("预置文件应保留，且目录中不应残留本次暂存对象：%v", d.files)
			}
			if wantErr || tc.skipRename {
				if len(d.removedIDs) != 0 || (tc.skipRename && len(d.stagedNames) != 0) {
					t.Fatalf("出现意外的暂存或删除：%v / %v", d.stagedNames, d.removedIDs)
				}
				return
			}
			if len(d.removedIDs) != 1 || d.removedIDs[0] != old.ID {
				t.Fatalf("应按 ID 删除本次暂存对象，实际删除 %v", d.removedIDs)
			}
			if err := upload("second update"); err != nil {
				t.Fatal(err)
			}
			if len(d.stagedNames) != 2 || d.stagedNames[0] == d.stagedNames[1] || len(d.files) != 2 {
				t.Fatalf("连续覆盖应使用不同暂存名并清理旧文件：%v / %v", d.stagedNames, d.files)
			}
		})
	}
}
