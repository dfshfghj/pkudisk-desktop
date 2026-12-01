package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func avatarInitial(name string) string {
	for _, first := range strings.TrimSpace(name) {
		return string(unicode.ToUpper(first))
	}
	return "账"
}

func (a *desktopApp) avatar(c *ui.Context) {
	name := strings.TrimSpace(a.user.Name)
	if name == "" {
		name = "账号"
	}
	button := ui.ButtonBase(c).Size(36, 36).Radius(18).Label(name).Tooltip(name)
	fill := ui.Hex("#565662")
	if button.Hovered() || a.settingsOpen {
		fill = ui.Hex("#41414c")
	}
	button.Background(fill).Row().Center().Children(func() {
		ui.Text(c, avatarInitial(name)).FontSize(16).Bold().TextColor(ui.Hex("#ffffff"))
	})
	button.PopoverMenuButton(func(m *ui.Menu) {
		m.Item(name).Disabled(true)
		m.Separator()
		if m.Item("设置").Chosen() {
			a.openSettings()
		}
		if m.Item("最小化到托盘").Disabled(a.tray == nil || a.window == nil).Chosen() {
			a.window.Hide()
		}
		if m.Item("退出登录").Disabled(a.busy != "" || len(a.mounts) > 0).Chosen() {
			a.signOut()
		}
	})
}

func (a *desktopApp) openSettings() {
	a.settingsOpen = true
	a.rclonePathInput = a.prefs.RclonePath
	if a.window != nil {
		a.openAtLogin = mygo.App.OpenAtLogin()
	}
	a.refreshQuota()
}

func (a *desktopApp) resetQuota() {
	a.quota, a.quotaLoading, a.quotaError = nil, false, ""
}

func (a *desktopApp) refreshQuota() {
	client := a.client
	if client == nil || a.window == nil || a.quotaLoading {
		return
	}
	a.quotaLoading, a.quotaError = true, ""
	go func() {
		value, err := client.UserQuota(a.ctx)
		a.window.Update(func() {
			if a.client != client {
				return
			}
			a.quotaLoading = false
			if err != nil {
				a.quotaError = err.Error()
			} else {
				a.quota = &value
			}
		})
	}()
}

func (a *desktopApp) settingsView(c *ui.Context, height float32) {
	t := c.Theme()
	ui.Column(c).Grow(1).MinWidth(0).Children(func() {
		ui.Row(c).Height(56).Shrink(0).PaddingX(22).Gap(9).AlignItems(ui.Center).Children(func() {
			if iconButton(c, "back", "返回", 30, false, false) {
				a.settingsOpen = false
			}
			ui.Text(c, "设置").FontSize(21).Bold()
		})
		ui.Box(c).Height(1).Shrink(0).Background(t.Border)
		ui.Scroll(c).Height(max(0, height-57)).Shrink(0).KeepScrollbars(true).Children(func() {
			ui.Column(c).MaxWidth(850).Padding(16, 24, 24).Gap(14).Children(func() {
				if a.settingsError != "" {
					ui.Text(c, a.settingsError).TextColor(t.Danger)
				} else if a.prefsErr != nil {
					ui.Text(c, a.prefsErr.Error()).TextColor(t.Danger)
				}
				settingsCard(c, "启动与托盘", func() {
					open := a.openAtLogin
					if ui.Checkbox(c, &open, "登录系统时启动北大网盘").Disabled(a.window == nil).Changed() {
						a.settingsError = ""
						if err := mygo.App.SetOpenAtLogin(open); err != nil {
							a.settingsError = "修改开机自启动失败：" + err.Error()
						}
						a.openAtLogin = mygo.App.OpenAtLogin()
					}
					minimize := a.prefs.MinimizeToTray
					if ui.Checkbox(c, &minimize, "最小化或关闭窗口时保留在托盘").Disabled(a.tray == nil).Changed() {
						next := a.prefs
						next.MinimizeToTray = minimize
						a.updatePreferences(next)
					}
					if a.trayError != "" {
						ui.Text(c, "当前桌面无法使用托盘："+a.trayError).FontSize(12).TextColor(t.TextMuted)
					}
				})
				settingsCard(c, "个人网盘用量", func() { a.quotaView(c) })
				settingsCard(c, "已保存的挂载", func() { a.savedMountsView(c) })
			})
		})
	})
}

func settingsCard(c *ui.Context, title string, body func()) {
	t := c.Theme()
	ui.Column(c).Padding(16).Radius(8).Gap(10).Background(t.Background).Border(1, t.Border).Children(func() {
		ui.Text(c, title).FontSize(15).Bold()
		body()
	})
}

func (a *desktopApp) quotaView(c *ui.Context) {
	t := c.Theme()
	if a.client == nil {
		ui.Text(c, "登录后可查看用量和配额").TextColor(t.TextMuted)
		return
	}
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		value := "正在读取个人配额…"
		if a.quota != nil {
			used := formatBytes(a.quota.Used)
			switch {
			case a.quota.Allocated < 0:
				value = fmt.Sprintf("已用 %s · 无配额上限", used)
			default:
				value = fmt.Sprintf("已用 %s / 配额 %s", used, formatBytes(a.quota.Allocated))
			}
		} else if a.quotaError != "" {
			value = "配额暂不可用"
		}
		ui.Text(c, value).Grow(1).MinWidth(0).SingleLine()
		if ui.Button(c, "刷新配额").Disabled(a.quotaLoading).Clicked() {
			a.refreshQuota()
		}
	})
	if a.quota != nil && a.quota.Allocated > 0 {
		ratio := float64(a.quota.Used) / float64(a.quota.Allocated)
		ui.Progress(c, min(1, ratio)).Label("个人配额使用率")
	}
	if a.quotaError != "" {
		ui.Text(c, a.quotaError).TextColor(t.Danger).FontSize(12)
	}
}

func (a *desktopApp) savedMountsView(c *ui.Context) {
	t := c.Theme()
	if a.client == nil {
		ui.Text(c, "登录后可管理此账号的挂载").TextColor(t.TextMuted)
		return
	}
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, "再次打开应用并登录同一账号时，自动恢复已启用的挂载。").
			FontSize(12).TextColor(t.TextMuted).Grow(1).MinWidth(0)
		if ui.Button(c, "添加挂载").Disabled(a.prefsErr != nil).Clicked() {
			a.newMount("")
		}
	})
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.TextInput(c, &a.rclonePathInput).Label("rclone 可执行文件").Placeholder("rclone 路径，留空自动查找").Grow(1).MinWidth(0)
		value := strings.TrimSpace(a.rclonePathInput)
		if ui.Button(c, "保存路径").Disabled(value == a.prefs.RclonePath || a.prefsErr != nil).Clicked() {
			if value != "" && !filepath.IsAbs(value) {
				a.settingsError = "请输入 rclone 可执行文件的绝对路径"
			} else {
				next := a.prefs
				next.RclonePath = value
				a.updatePreferences(next)
			}
		}
	})
	count := 0
	for _, config := range a.prefs.Mounts {
		if config.UserID == a.user.ID {
			a.savedMountRow(c.Key(mountTargetKey(config.Target)), config)
			count++
		}
	}
	if count == 0 {
		ui.Text(c, "暂无已保存的挂载").FontSize(12).TextColor(t.TextMuted)
	}
}

func (a *desktopApp) savedMountRow(c *ui.Context, config savedMount) {
	key := mountTargetKey(config.Target)
	process, problem := a.mounts[key], a.mountErrors[key]
	status := "已暂停"
	switch {
	case process != nil && process.stopping:
		status = "正在卸载"
	case process != nil && process.started:
		status = "挂载进程运行中"
	case process != nil:
		status = "正在启动"
	case problem != "":
		status = "挂载失败"
	case config.Enabled:
		status = "等待启动"
	}
	mode := "可写"
	if config.ReadOnly {
		mode = "只读"
	}
	t := c.Theme()
	ui.Box(c).Height(1).Background(t.Border)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
			ui.Text(c, config.Target).FontSize(14).Bold().SingleLine()
			ui.Text(c, config.sourceName()+" · "+mode+" · "+status).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
		if config.Enabled {
			if process == nil && ui.Button(c, "重试").Clicked() {
				a.launchMount(config)
			}
			if ui.Button(c, "暂停").Disabled(process != nil && process.stopping).Clicked() {
				a.setMountEnabled(config, false)
			}
		} else {
			if ui.Button(c, "启用").Disabled(process != nil).Clicked() {
				a.setMountEnabled(config, true)
			}
			if ui.Button(c, "编辑").Disabled(process != nil).Clicked() {
				a.editMount(config)
			}
			if ui.Button(c, "移除").Disabled(process != nil).Clicked() {
				a.removeMount(config)
			}
		}
	})
	if problem != "" {
		ui.Text(c, problem).FontSize(12).TextColor(t.Danger).MaxLines(3).Tooltip(problem)
	}
}
