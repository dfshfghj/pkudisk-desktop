package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"bdwp/mount"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type runningMount struct {
	config   savedMount
	cancel   context.CancelFunc
	started  bool
	stopping bool
}

func mountTargetKey(target string) string {
	key := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func normalizeTarget(raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if runtime.GOOS == "windows" && len(target) == 2 && filepath.VolumeName(target) == target {
		return strings.ToUpper(target), nil
	}
	if !filepath.IsAbs(target) {
		if runtime.GOOS == "windows" {
			return "", errors.New("请输入盘符，例如 R:，或目录的绝对路径")
		}
		return "", errors.New("请输入挂载目录的绝对路径")
	}
	if runtime.GOOS == "windows" && filepath.Dir(target) == target {
		if volume := filepath.VolumeName(target); len(volume) == 2 {
			return strings.ToUpper(volume), nil
		}
	}
	return filepath.Clean(target), nil
}

func (a *desktopApp) newMount(remote string) {
	a.mountRemote, a.mountPoint, a.mountReadOnly = remote, "", false
	a.editingMountTarget = ""
	a.mountInputError, a.mountOpen = "", true
}

func (a *desktopApp) editMount(config savedMount) {
	a.mountRemote, a.mountPoint, a.mountReadOnly = config.Remote, config.Target, config.ReadOnly
	a.editingMountTarget = config.Target
	a.mountInputError, a.mountOpen = "", true
}

func (a *desktopApp) mountDialog(c *ui.Context) {
	ui.Modal(c, &a.mountOpen, func() {
		ui.Column(c).Width(448).Gap(12).Children(func() {
			ui.Text(c, "保存挂载").FontSize(20).Bold()
			ui.Text(c, "网盘目录").FontSize(13).Bold()
			ui.TextInput(c, &a.mountRemote).Placeholder("留空挂载全部文档库").Label("网盘目录")
			ui.Text(c, "挂载点").FontSize(13).Bold()
			placeholder := "现有空目录的绝对路径"
			if runtime.GOOS == "windows" {
				placeholder = "空闲盘符，例如 R:"
			}
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.TextInput(c, &a.mountPoint).Placeholder(placeholder).Label("挂载点").Grow(1)
				if runtime.GOOS != "windows" && ui.Button(c, "选择目录…").Clicked() {
					a.chooseMountFolder()
				}
			})
			ui.Checkbox(c, &a.mountReadOnly, "只读挂载")
			if a.mountInputError != "" {
				ui.Text(c, a.mountInputError).TextColor(c.Theme().Danger)
			}
			ui.Row(c).Justify(ui.End).Gap(8).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					a.mountOpen = false
				}
				label := "保存为暂停"
				if a.editingMountTarget != "" {
					label = "保存"
				}
				if ui.Button(c, label).Disabled(strings.TrimSpace(a.mountPoint) == "").Clicked() {
					a.addMount(false)
				}
				if a.editingMountTarget == "" && ui.PrimaryButton(c, "保存并启用").Disabled(strings.TrimSpace(a.mountPoint) == "").Clicked() {
					a.addMount(true)
				}
			})
		})
	})
}

func (a *desktopApp) chooseMountFolder() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.window, Title: "选择挂载目录", Directory: true,
		})
		a.window.Update(func() {
			if len(paths) > 0 {
				a.mountPoint = paths[0]
			}
			if err != nil {
				a.mountInputError = err.Error()
			}
		})
	}()
}

func (a *desktopApp) addMount(enabled bool) {
	target, err := normalizeTarget(a.mountPoint)
	if err != nil {
		a.mountInputError = err.Error()
		return
	}
	for _, item := range a.prefs.Mounts {
		if item.UserID == a.user.ID && mountTargetKey(item.Target) == mountTargetKey(target) {
			if a.editingMountTarget != "" && mountTargetKey(item.Target) == mountTargetKey(a.editingMountTarget) {
				continue
			}
			a.mountInputError = "此挂载点已有保存的配置"
			return
		}
	}
	config := savedMount{
		UserID: a.user.ID, Remote: strings.Trim(strings.TrimSpace(a.mountRemote), "/"),
		Target: target, Enabled: enabled, ReadOnly: a.mountReadOnly,
	}
	previous := a.editingMountTarget
	if previous == "" {
		previous = target
	}
	if !a.replaceMount(config, previous) {
		a.mountInputError = a.settingsError
		return
	}
	delete(a.mountErrors, mountTargetKey(previous))
	a.mountOpen = false
	if enabled {
		a.launchMount(config)
	}
}

func (a *desktopApp) restoreMounts() {
	for _, config := range a.prefs.Mounts {
		if config.UserID == a.user.ID && config.Enabled {
			a.launchMount(config)
		}
	}
}

func (a *desktopApp) setMountEnabled(config savedMount, enabled bool) {
	config.Enabled = enabled
	if !a.saveMount(config) {
		return
	}
	key := mountTargetKey(config.Target)
	delete(a.mountErrors, key)
	if enabled {
		a.launchMount(config)
	} else if process := a.mounts[key]; process != nil {
		process.stopping = true
		process.cancel()
	}
}

func (a *desktopApp) launchMount(config savedMount) {
	client, key := a.client, mountTargetKey(config.Target)
	if client == nil || a.quitting || config.UserID != a.user.ID || a.mounts[key] != nil {
		return
	}
	delete(a.mountErrors, key)
	ctx, cancel := context.WithCancel(a.ctx)
	configuredExecutable := a.prefs.RclonePath
	process := &runningMount{config: config, cancel: cancel}
	a.mounts[key] = process
	go func() {
		var logs mountLog
		executable := desktopRclone(configuredExecutable)
		options := mount.RunOptions{
			Remote: config.Remote, ReadOnly: config.ReadOnly, Managed: true, Output: &logs, Executable: executable,
			OnStarted: func() {
				a.window.Update(func() {
					if a.mounts[key] == process {
						process.started = true
					}
				})
			},
		}
		err := mount.Run(ctx, client, config.Target, options)
		stopped := ctx.Err() != nil
		cancel()
		a.window.Update(func() {
			delete(a.mounts, key)
			if err == nil && !stopped {
				err = errors.New("挂载进程已退出")
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				detail := strings.TrimSpace(string(logs.tail))
				a.mountErrors[key] = err.Error()
				if detail != "" {
					a.mountErrors[key] += " · " + detail
				}
				a.notice = config.Target + "：" + a.mountErrors[key]
				if a.quitting {
					a.quitMountError = true
				}
			}
			if a.quitting && len(a.mounts) == 0 {
				if a.quitMountError {
					a.quitting, a.quitMountError = false, false
					a.showWindow()
					a.openSettings()
				} else {
					mygo.App.Quit()
				}
			} else if stopped && a.client != nil && a.client != client {
				a.restoreMounts()
			}
		})
	}()
}

func desktopRclone(configured string) string {
	if configured != "" {
		return configured
	}
	executable, err := exec.LookPath("rclone")
	if err == nil {
		return executable
	}
	if runtime.GOOS == "darwin" {
		for _, candidate := range []string{"/opt/homebrew/bin/rclone", "/usr/local/bin/rclone", "/opt/local/bin/rclone"} {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				return candidate
			}
		}
	}
	return ""
}

func (a *desktopApp) stopAllMounts() {
	for _, process := range a.mounts {
		process.stopping = true
		process.cancel()
	}
}

func (a *desktopApp) mountSummary() string {
	if n := len(a.mounts); n > 0 {
		return fmt.Sprintf("%d 个挂载进程", n)
	}
	return ""
}

type mountLog struct {
	tail []byte
}

func (m *mountLog) Write(data []byte) (int, error) {
	const keep = 2048
	n := len(data)
	if n > keep {
		data = data[n-keep:]
		m.tail = m.tail[:0]
	}
	m.tail = append(m.tail, data...)
	if len(m.tail) > keep {
		m.tail = append(m.tail[:0], m.tail[len(m.tail)-keep:]...)
	}
	return n, nil
}
