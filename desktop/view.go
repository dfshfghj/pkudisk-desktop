package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"bdwp/disk"
	"github.com/egoist/mygo/ui"
)

func (a *desktopApp) view(c *ui.Context) {
	a.shell(c)
	if a.client == nil {
		return
	}
	ui.Modal(c, &a.actionOpen, func() {
		ui.Column(c).Width(360).Gap(12).Children(func() {
			ui.Text(c, a.action).FontSize(19).Bold()
			label := "名称"
			if a.action == "移动到" {
				label = "目标文档库/目录"
			}
			submit := ui.TextInput(c, &a.input).Placeholder(label).Label(label).AutoFocus().Submitted()
			ui.Row(c).Justify(ui.End).Gap(8).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					a.actionOpen = false
				}
				if ui.PrimaryButton(c, "保存").Disabled(strings.TrimSpace(a.input) == "").Clicked() || submit {
					a.commitName()
				}
			})
		})
	})
	a.mountDialog(c)
}

func (a *desktopApp) loginView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Center().Padding(24).Children(func() {
		ui.Column(c).Width(448).Padding(32).Gap(14).Background(t.Surface).Border(1, t.Border).Radius(18).
			Shadow(0, 10, 40, 0, ui.RGBA(15, 39, 54, 0.10)).Children(func() {
			ui.Image(c, brandBitmap).Size(42, 42).Radius(8)
			ui.Text(c, "北大网盘").FontSize(32).Bold()
			if a.challenge != nil {
				a.challengeForm(c)
			} else if a.busy != "" {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c)
					ui.Text(c, a.busy).TextColor(t.TextMuted)
				})
			} else {
				ui.Text(c, "使用北京大学统一身份认证登录").FontSize(15).TextColor(t.TextMuted)
				if a.nativeLogin {
					a.passwordForm(c)
				} else {
					if ui.PrimaryButton(c, "打开官方登录窗口").Height(42).Clicked() {
						a.officialLogin()
					}
					if ui.Button(c, "使用账号和密码").Height(38).Clicked() {
						a.nativeLogin, a.notice = true, ""
					}
				}
			}
			if a.notice != "" {
				ui.Text(c, a.notice).TextColor(t.Danger)
			}
		})
	})
}

func (a *desktopApp) passwordForm(c *ui.Context) {
	ui.Text(c, "账号").Bold()
	ui.TextInput(c, &a.username).Placeholder("学号、工号或手机号").Label("账号").Height(37)
	ui.Text(c, "密码").Bold()
	submit := ui.TextInput(c, &a.password).Password().Placeholder("统一身份认证密码").Label("密码").Height(37).Submitted()
	if ui.PrimaryButton(c, "登录").Height(40).Disabled(a.username == "" || a.password == "").Clicked() || submit {
		a.submitPassword()
	}
	if ui.Button(c, "返回其他登录方式").Clicked() {
		a.nativeLogin, a.password, a.notice = false, "", ""
	}
}

func (a *desktopApp) challengeForm(c *ui.Context) {
	prompt := a.challenge
	ui.Text(c, string(prompt.challenge.Kind)).FontSize(18).Bold()
	if prompt.challenge.Message != "" {
		ui.Text(c, prompt.challenge.Message).TextColor(c.Theme().TextMuted)
	}
	if prompt.bitmap != nil {
		ui.Image(c, prompt.bitmap).Size(176, 59).Fit(ui.Contain).
			Background(ui.Hex("#ffffff")).Radius(7)
	}
	input := ui.TextInput(c, &a.code).Label(string(prompt.challenge.Kind)).Placeholder("输入验证码").Height(37).AutoFocus()
	submit := input.Submitted()
	ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c, "取消登录").Clicked() && a.authCancel != nil {
			a.authCancel()
		}
		if ui.PrimaryButton(c, "确认").Disabled(strings.TrimSpace(a.code) == "").Clicked() || submit {
			a.submitCode()
		}
	})
}

func (a *desktopApp) fileTable(c *ui.Context, rows []disk.Entry, height float32) {
	cols := []ui.TableColumn{
		{Title: "名称", ID: "name", MinWidth: 155, Sortable: true},
		{Title: "操作", ID: "actions", Width: 62},
		{Title: "修改时间", ID: "modified", Width: 148, Sortable: true},
		{Title: "大小", ID: "size", Width: 84, Align: ui.End, Sortable: true},
	}
	a.table.Key = func(i int) any { return rows[i].ID }
	a.table.Label = func(i int) string { return rows[i].Name }
	a.table.Selected, a.table.Sort = &a.selected, &a.sort
	a.table.RowHeight = 43
	table := ui.Table(c, &a.table, cols, len(rows), func(row, col int) {
		entry := rows[row]
		switch col {
		case 0:
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Image(c, entryIcon(entry)).Size(23, 23)
				ui.Column(c).Grow(1).MinWidth(0).Children(func() {
					ui.Text(c, entry.Name).SingleLine().FontSize(14)
					if location := a.resultLocation(entry.ParentPath); location != "" {
						ui.Text(c, location).SingleLine().FontSize(10).TextColor(c.Theme().TextMuted)
					}
				})
			})
		case 1:
			actions := ui.ButtonBase(c).Label("文件操作").Tooltip("文件操作").Size(27, 27).Radius(5).
				Disabled(a.busy != "" || a.browsingFolder() && len(a.trail) == 0)
			actions.Row().Center().Children(func() { ui.Icon(c, originalIcons["more"]).Size(14, 14) })
			actions.PopoverMenuButton(func(m *ui.Menu) { a.fileMenu(m, entry) })
		case 2:
			ui.Text(c, fileModified(entry)).SingleLine()
		case 3:
			ui.Text(c, fileSize(entry)).SingleLine()
		}
	}).Disabled(a.busy != "").Height(height).Shrink(0).Scrollbars(true).KeepScrollbars(true)
	if table.Submitted() {
		if entry, ok := selectedRow(rows, a.selected); ok {
			a.open(entry)
		}
	}
}

func selectedRow(rows []disk.Entry, index int) (disk.Entry, bool) {
	if index >= 0 && index < len(rows) {
		return rows[index], true
	}
	return disk.Entry{}, false
}

func (a *desktopApp) visibleRows() []disk.Entry {
	source := a.entries
	if a.search != nil {
		source = a.search.rows
	} else if a.favorites != nil {
		source = a.favorites.rows
	}
	rows := slices.Clone(source)
	slices.SortStableFunc(rows, func(left, right disk.Entry) int {
		if left.IsDir != right.IsDir {
			if left.IsDir {
				return -1
			}
			return 1
		}
		var order int
		switch a.sort.Column {
		case "size":
			order = cmp.Compare(left.Size, right.Size)
		case "modified":
			order = modified(left).Compare(modified(right))
		}
		if order == 0 {
			order = cmp.Compare(strings.ToLower(left.Name), strings.ToLower(right.Name))
		}
		if a.sort.Descending {
			return -order
		}
		return order
	})
	return rows
}

func fileSize(entry disk.Entry) string {
	if entry.IsDir {
		return "—"
	}
	return formatBytes(entry.Size)
}

func formatBytes(size int64) string {
	n := float64(size)
	for _, unit := range []string{"B", "KiB", "MiB", "GiB", "TiB"} {
		if n < 1024 || unit == "TiB" {
			if unit == "B" {
				return fmt.Sprintf("%.0f %s", n, unit)
			}
			return fmt.Sprintf("%.1f %s", n, unit)
		}
		n /= 1024
	}
	return ""
}

func modified(entry disk.Entry) time.Time {
	if entry.Metadata.ClientMTime > 0 {
		return time.UnixMicro(entry.Metadata.ClientMTime)
	}
	value, _ := time.Parse(time.RFC3339Nano, entry.Modified)
	return value
}

func fileModified(entry disk.Entry) string {
	value := modified(entry)
	if value.IsZero() {
		return "—"
	}
	return value.Local().Format("2006-01-02 15:04")
}
