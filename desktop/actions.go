package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bdwp/disk"
	"github.com/egoist/mygo"
)

func (a *desktopApp) refreshAfter(ctx context.Context, client *disk.Client, folder disk.Entry, status string, operationErr error) (func(), error) {
	entries, err := client.List(ctx, folder.ID)
	return func() {
		if err == nil {
			a.entries = entries
			a.resetTable()
			a.children[folderKey(folder)] = folders(entries)
		}
		a.status = status
	}, errors.Join(operationErr, err)
}

func (a *desktopApp) upload() {
	client, folder := a.client, a.folder()
	if client == nil || folder.ID == "" {
		return
	}
	a.work("正在上传…", func(ctx context.Context) (func(), error) {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.window, Title: "选择要上传的文件", Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return nil, err
		}
		var completed int
		for _, name := range paths {
			if err = uploadFile(ctx, client, folder, name); err != nil {
				err = fmt.Errorf("%s：%w", filepath.Base(name), err)
				break
			}
			completed++
		}
		return a.refreshAfter(ctx, client, folder, fmt.Sprintf("已上传 %d 个文件", completed), err)
	})
}

func uploadFile(ctx context.Context, client *disk.Client, folder disk.Entry, name string) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("请选择普通文件")
	}
	_, err = client.Upload(ctx, file, disk.UploadOptions{
		ParentID: folder.ID, Name: info.Name(), Size: info.Size(), ModTime: info.ModTime(),
	})
	return err
}

func (a *desktopApp) download(entry disk.Entry) {
	client := a.client
	if client == nil || entry.IsDir {
		return
	}
	a.work("正在下载…", func(ctx context.Context) (func(), error) {
		name, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent: a.window, Title: "下载文件", DefaultPath: filepath.Base(entry.Name),
		})
		if err != nil || name == "" {
			return nil, err
		}
		output, err := os.CreateTemp(filepath.Dir(name), ".bdwp-download-*")
		if err != nil {
			return nil, err
		}
		defer os.Remove(output.Name())
		if err := errors.Join(client.Download(ctx, entry, output), output.Close()); err != nil {
			return nil, err
		}
		if err := os.Rename(output.Name(), name); err != nil {
			return nil, err
		}
		return func() { a.status = "已下载 " + entry.Name }, nil
	})
}

func (a *desktopApp) editName(action string, entry disk.Entry) {
	a.action, a.input, a.edit, a.actionOpen = action, entry.Name, entry, true
	if action == "移动到" {
		a.input = ""
	}
}

func (a *desktopApp) commitName() {
	name := strings.TrimSpace(a.input)
	if name == "" {
		return
	}
	folder, client, target, action := a.folder(), a.client, a.edit, a.action
	a.actionOpen = false
	a.work("正在保存…", func(ctx context.Context) (func(), error) {
		var err error
		var movedTo disk.Entry
		switch action {
		case "新建文件夹":
			err = client.Mkdir(ctx, folder.ID, name)
		case "重命名":
			err = client.Rename(ctx, target, name)
		case "移动到":
			var destination disk.Entry
			destination, err = client.Resolve(ctx, name)
			if err == nil {
				switch {
				case !destination.IsDir || destination.ID == "":
					return nil, errors.New("请选择可写入的目标目录")
				case destination.ID == folder.ID:
					return nil, errors.New("文件已在目标目录")
				case destination.ID == target.ID || target.IsDir && strings.HasPrefix(destination.ID, target.ID+"/"):
					return nil, errors.New("不能移入自己或自己的子目录")
				default:
					err = client.Move(ctx, target, destination.ID)
					if err == nil {
						movedTo = destination
					}
				}
			}
		}
		if err != nil {
			return nil, err
		}
		status := "已保存 " + name
		if action == "移动到" {
			status = "已移动 " + target.Name
		}
		update, refreshErr := a.refreshAfter(ctx, client, folder, status, nil)
		return func() {
			update()
			if movedTo.ID != "" {
				key := folderKey(movedTo)
				delete(a.children, key)
				delete(a.expanded, key)
			}
		}, refreshErr
	})
}

func (a *desktopApp) remove(entry disk.Entry) {
	client, folder := a.client, a.folder()
	a.work("正在处理…", func(ctx context.Context) (func(), error) {
		answer, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: a.window, Type: mygo.MessageWarning, Title: "移至回收站",
			Message: "将「" + entry.Name + "」移至网盘回收站？",
			Buttons: []string{"取消", "移至回收站"}, CancelButton: 0, DestructiveButtons: []int{1},
		})
		if err != nil || answer.Button != 1 {
			return nil, err
		}
		if err := client.Remove(ctx, entry); err != nil {
			return nil, err
		}
		return a.refreshAfter(ctx, client, folder, "已移至回收站", nil)
	})
}
