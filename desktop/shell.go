package main

import (
	"embed"
	"fmt"
	"path"
	"strings"

	"bdwp/disk"
	"github.com/egoist/mygo/ui"
)

const titleHeight = 56

//go:embed assets/*.svg
var assetFiles embed.FS

//go:embed assets/app.png
var applicationIcon []byte

var (
	brandBitmap, _ = ui.DecodeBitmap(applicationIcon)
	originalIcons  = loadIcons()
	primaryRed     = ui.Hex("#b92b35")
)

func loadIcons() map[string]*ui.SVG {
	entries, _ := assetFiles.ReadDir("assets")
	icons := make(map[string]*ui.SVG, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		data, _ := assetFiles.ReadFile("assets/" + name)
		icons[strings.TrimSuffix(name, ".svg")] = ui.MustParseSVG(data)
	}
	return icons
}

func entryIcon(entry disk.Entry) *ui.SVG {
	if entry.IsDir {
		return originalIcons["folder"]
	}
	switch strings.ToLower(path.Ext(entry.Name)) {
	case ".pdf":
		return originalIcons["pdf"]
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".heic":
		return originalIcons["image"]
	case ".zip", ".7z", ".rar", ".tar", ".gz":
		return originalIcons["archive"]
	default:
		return originalIcons["file"]
	}
}

func (a *desktopApp) shell(c *ui.Context) {
	t := *c.Theme()
	if t.Dark {
		t.Background = ui.Hex("#242425")
		t.Surface = ui.Hex("#1d1d1f")
		t.SurfaceHover = ui.Hex("#303032")
		t.SurfacePressed = ui.Hex("#3a3a3d")
		t.Border = ui.Hex("#39393c")
		t.Text = ui.Hex("#ededee")
		t.TextMuted = ui.Hex("#aaaab0")
		t.Accent = ui.Hex("#3a3a3d")
		t.AccentHover = ui.Hex("#47474b")
		t.AccentPressed = ui.Hex("#515156")
		t.Focus = ui.Hex("#a4a4ad")
	} else {
		t.Background = ui.Hex("#f3f3f4")
		t.Surface = ui.Hex("#fcfcfd")
		t.SurfaceHover = ui.Hex("#ededee")
		t.SurfacePressed = ui.Hex("#e3e3e6")
		t.Border = ui.Hex("#dedee1")
		t.Text = ui.Hex("#242427")
		t.TextMuted = ui.Hex("#646469")
		t.Accent = ui.Hex("#e3e3e6")
		t.AccentHover = ui.Hex("#dadade")
		t.AccentPressed = ui.Hex("#d1d1d5")
		t.Focus = ui.Hex("#686871")
	}
	t.AccentText = t.Text
	c.SetTheme(&t)

	_, height := c.Size()
	header := max(titleHeight, c.TitleBar().Bottom)
	body := max(0, height-header-1)
	ui.Column(c).Fill().Background(t.Surface).Children(func() {
		a.titleBar(c, header)
		ui.Box(c).Height(1).Shrink(0).Background(t.Border)
		if a.client == nil {
			ui.Column(c).Height(body).Children(func() {
				if a.settingsOpen {
					a.settingsView(c, body)
				} else {
					a.loginView(c)
				}
			})
			return
		}
		ui.Row(c).Height(body).AlignItems(ui.Stretch).Children(func() {
			a.rail(c)
			if a.settingsOpen {
				a.settingsView(c, body)
				return
			}
			if !a.treeHidden {
				a.sidebar(c, body)
			}
			a.workspace(c, body)
		})
	})
}

func (a *desktopApp) titleBar(c *ui.Context, height float32) {
	bar := c.TitleBar()
	t := c.Theme()
	ui.Row(c).Height(height).Shrink(0).Padding(0, bar.Right+13, 0, bar.Left+13).
		Gap(12).AlignItems(ui.Center).Background(t.Surface).Children(func() {
		ui.Row(c).Grow(1).MinWidth(125).Height(height).Gap(9).AlignItems(ui.Center).DragWindow().Children(func() {
			ui.Image(c, brandBitmap).Size(28, 28).Radius(6)
			ui.Text(c, "北大网盘").FontSize(17).Bold().SingleLine()
		})
		if a.client != nil && !a.settingsOpen {
			if ui.SearchField(c, &a.globalQuery).Placeholder("在全部文档库中搜索").Label("全盘搜索").
				Width(344).MinWidth(160).Height(32).Background(t.Background).Submitted() && a.busy == "" {
				a.searchFiles(a.globalQuery, "", 0)
			}
		}
		ui.Box(c).Grow(1).Height(height).DragWindow()
	})
}

func (a *desktopApp) rail(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Width(55).Shrink(0).Background(t.Background).AlignItems(ui.Center).PaddingY(12).Gap(8).Children(func() {
		label := "隐藏目录树"
		if a.settingsOpen {
			label = "返回文档"
		} else if a.treeHidden {
			label = "显示目录树"
		}
		if iconButton(c, "folder", label, 36, !a.treeHidden && !a.settingsOpen, false) {
			if a.settingsOpen {
				a.settingsOpen = false
			} else {
				a.treeHidden = !a.treeHidden
			}
		}
		ui.Spacer(c)
		if iconButton(c, "mount", "挂载", 36, len(a.mounts) > 0, a.busy != "" || !a.browsingFolder() && !a.settingsOpen) {
			if a.settingsOpen || len(a.mounts) > 0 {
				a.openSettings()
			} else {
				a.newMount(libraryPath(a.trail))
			}
		}
		a.avatar(c)
	})
	ui.Box(c).Width(1).Shrink(0).Background(t.Border)
}

func iconButton(c *ui.Context, icon, label string, size float32, active, disabled bool) bool {
	button := ui.ButtonBase(c).Size(size, size).Radius(6).Label(label).Tooltip(label).Disabled(disabled)
	if active || button.Hovered() {
		button.Background(c.Theme().SurfacePressed)
	}
	button.Row().Center().Children(func() {
		glyph := ui.Icon(c, originalIcons[icon]).Size(19, 19)
		if icon == "folder" {
			glyph.Opacity(0.8)
		}
		if label == "前进" {
			glyph.Rotate(180)
		}
		if disabled {
			glyph.Opacity(0.4)
		}
	})
	return button.Clicked()
}

func (a *desktopApp) sidebar(c *ui.Context, height float32) {
	t := c.Theme()
	ui.Column(c).Width(225).Shrink(0).Background(t.Background).Children(func() {
		ui.Text(c, "文档").Height(44).Padding(14, 14, 0).FontSize(12).Bold().TextColor(t.TextMuted)
		ui.Scroll(c).Height(max(0, height-44)).Shrink(0).Scrollbars(true).KeepScrollbars(true).TrackScroll(&a.treeScroll).Children(func() {
			ui.Column(c).Padding(0, 8, 16).Gap(2).Children(func() {
				if a.treeLabel(c, "收藏夹", "favorites", a.favorites != nil) {
					a.browseFavorites(nil)
				}
				if a.treeLabel(c, "全部文档库", "library", len(a.trail) == 0 && a.browsingFolder()) {
					a.browse(nil)
				}
				if len(a.groups) == 0 {
					for _, library := range a.libraries {
						a.treeFolder(c.Key(library.ID), []disk.Entry{library}, "library", 0)
					}
				} else {
					for _, group := range a.groups {
						a.treeGroup(c.Key(group.ID), group, 0)
					}
				}
			})
		})
	})
	ui.Box(c).Width(1).Shrink(0).Background(t.Border)
}

func (a *desktopApp) treeGroup(c *ui.Context, group disk.LibraryGroup, depth int) {
	if len(group.Entries) == 0 && len(group.Subtypes) == 0 {
		return
	}
	name, icon := group.Name, "library"
	switch group.ID {
	case "user_doc_lib":
		icon = "personal"
	case "department_doc_lib":
		icon = "department"
	}
	if name == "" {
		name = "文档库"
	}
	collapsed := a.expanded["group:"+group.ID]
	ui.Row(c).AlignItems(ui.Center).PaddingLeft(float32(depth) * 11).Children(func() {
		if treeDisclosure(c, name, !collapsed, false) {
			a.expanded["group:"+group.ID] = !collapsed
		}
		if a.treeLabel(c, name, icon, false) {
			a.expanded["group:"+group.ID] = !collapsed
		}
	})
	if collapsed {
		return
	}
	for _, library := range group.Entries {
		a.treeFolder(c.Key(library.ID), []disk.Entry{library}, icon, depth+1)
	}
	for _, subgroup := range group.Subtypes {
		a.treeGroup(c.Key(subgroup.ID), subgroup, depth+1)
	}
}

func (a *desktopApp) treeFolder(c *ui.Context, trail []disk.Entry, icon string, depth int) {
	node := trail[len(trail)-1]
	key := folderKey(node)
	children, loaded := a.children[key]
	expanded := a.expanded[key] && loaded
	active := a.browsingFolder() && sameFolder(a.folder(), node)
	ui.Row(c).AlignItems(ui.Center).PaddingLeft(float32(min(depth, 9)) * 11).Children(func() {
		if loaded && len(children) == 0 {
			ui.Box(c).Width(20).Shrink(0)
		} else if treeDisclosure(c, node.Name, expanded, a.busy != "") {
			a.toggleFolder(node)
		}
		if a.treeLabel(c, node.Name, icon, active) {
			a.browse(trail)
		}
	})
	if expanded {
		for _, child := range children {
			path := append(append([]disk.Entry(nil), trail...), child)
			a.treeFolder(c.Key(child.ID), path, "folder", depth+1)
		}
	}
}

func treeDisclosure(c *ui.Context, name string, expanded, disabled bool) bool {
	arrow, label := "›", "展开 "+name
	if expanded {
		arrow, label = "⌄", "折叠 "+name
	}
	button := ui.ButtonBase(c).Size(20, 29).Shrink(0).Label(label).Disabled(disabled)
	button.Row().Center().Children(func() { ui.Text(c, arrow).TextColor(c.Theme().TextMuted) })
	return button.Clicked()
}

func (a *desktopApp) treeLabel(c *ui.Context, label, icon string, active bool) bool {
	t := c.Theme()
	button := ui.ButtonBase(c).Grow(1).MinWidth(0).Height(34).Radius(6).Label(label).
		Disabled(a.busy != "").Selected(active)
	if active || button.Hovered() {
		button.Background(t.SurfacePressed)
	}
	button.Row().AlignItems(ui.Center).Clip().PaddingX(6).Gap(7).Children(func() {
		ui.Image(c, originalIcons[icon]).Size(19, 19).Shrink(0)
		ui.Text(c, label).SingleLine().MinWidth(0).Grow(1).FontSize(13)
	})
	return button.Clicked()
}

func (a *desktopApp) workspace(c *ui.Context, height float32) {
	t := c.Theme()
	rows := a.visibleRows()
	ui.Column(c).Grow(1).MinWidth(0).Padding(11, 16, 0).Children(func() {
		a.breadcrumbs(c)
		a.fileToolbar(c)
		ui.Box(c).Height(1).Shrink(0).Background(t.Border)
		viewport := max(0, height-11-38-46-1-33)
		if len(rows) == 0 {
			a.fileTable(c, rows, min(38, viewport))
			ui.Column(c).Height(max(0, viewport-38)).Center().Children(func() {
				msg := "此目录为空"
				if a.search != nil {
					msg = "没有匹配的文件"
				} else if a.favorites != nil {
					msg = "暂无收藏"
				}
				ui.Text(c, msg).TextColor(t.TextMuted).FontSize(14)
			})
		} else {
			a.fileTable(c, rows, viewport)
		}
		a.fileStatus(c, len(rows))
	})
}

func (a *desktopApp) breadcrumbs(c *ui.Context) {
	busy := a.busy != ""
	ui.Row(c).Height(38).Shrink(0).Gap(5).AlignItems(ui.Center).Children(func() {
		if iconButton(c, "back", "后退", 29, false, busy || a.historyAt == 0 && a.browsingFolder()) {
			switch {
			case a.favorites != nil && len(a.favorites.trail) > 0:
				a.browseFavorites(a.favorites.trail[:len(a.favorites.trail)-1])
			case a.browsingFolder():
				a.loadFolder(a.history[a.historyAt-1], a.historyAt-1)
			default:
				a.leaveSpecialView()
			}
		}
		if iconButton(c, "back", "前进", 29, false, busy || !a.browsingFolder() || a.historyAt+1 >= len(a.history)) {
			a.loadFolder(a.history[a.historyAt+1], a.historyAt+1)
		}
		canGoUp := a.browsingFolder() && len(a.trail) > 0 || a.favorites != nil && len(a.favorites.trail) > 0
		if iconButton(c, "up", "上一级", 29, false, busy || !canGoUp) {
			if a.favorites != nil {
				a.browseFavorites(a.favorites.trail[:len(a.favorites.trail)-1])
			} else {
				a.browse(a.trail[:len(a.trail)-1])
			}
		}
		ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Height(33).Children(func() {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if a.search != nil {
					ui.Text(c, "搜索结果  /  "+a.search.keyword).SingleLine().Bold()
					return
				}
				if a.favorites != nil {
					if ui.Button(c, "收藏夹").Height(27).Disabled(busy || len(a.favorites.trail) == 0).Clicked() {
						a.browseFavorites(nil)
					}
					for i, category := range a.favorites.trail {
						ui.Text(c, "›").TextColor(c.Theme().TextMuted)
						if ui.Button(c.Key(category.id), category.name).Height(27).Disabled(busy || i+1 == len(a.favorites.trail)).Clicked() {
							a.browseFavorites(a.favorites.trail[:i+1])
						}
					}
					return
				}
				if ui.Button(c, "全部文档库").Height(27).Disabled(busy || len(a.trail) == 0).Clicked() {
					a.browse(nil)
				}
				for i, entry := range a.trail {
					ui.Text(c, "›").TextColor(c.Theme().TextMuted)
					if i+1 == len(a.trail) {
						ui.Text(c, entry.Name).SingleLine().Bold().PaddingX(4)
					} else if ui.Button(c.Key(entry.ID), entry.Name).Height(27).Disabled(busy).Clicked() {
						a.browse(a.trail[:i+1])
					}
				}
			})
		})
	})
}

func (a *desktopApp) fileToolbar(c *ui.Context) {
	busy, editing := a.busy != "", len(a.trail) > 0 && a.browsingFolder()
	ui.Row(c).Height(46).Shrink(0).Gap(7).AlignItems(ui.Center).Children(func() {
		upload := ui.ButtonBase(c).Height(30).PaddingX(10).Radius(6).Label("上传文件").Disabled(busy || !editing)
		ink := ui.Hex("#ffffff")
		switch {
		case busy || !editing:
			upload.Background(c.Theme().SurfacePressed)
			ink = c.Theme().TextMuted
		case upload.Hovered():
			upload.Background(ui.Hex("#a1232d"))
		default:
			upload.Background(primaryRed)
		}
		upload.Row().AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Icon(c, originalIcons["upload"]).Size(17, 17).TextColor(ink)
			ui.Text(c, "上传文件").FontSize(13).Bold().TextColor(ink)
		})
		if upload.Clicked() {
			a.upload()
		}
		create := ui.ButtonBase(c).Height(30).PaddingX(9).Radius(6).Label("新建文件夹").Disabled(busy || !editing)
		create.Background(c.Theme().Background)
		if create.Hovered() && !busy && editing {
			create.Background(c.Theme().SurfacePressed)
		}
		create.Row().AlignItems(ui.Center).Gap(5).Children(func() {
			ink := c.Theme().Text
			if busy || !editing {
				ink = c.Theme().TextMuted
			}
			ui.Icon(c, originalIcons["new"]).Size(16, 16).TextColor(ink)
			ui.Text(c, "新建文件夹").FontSize(13).TextColor(ink)
		})
		if create.Clicked() {
			a.editName("新建文件夹", disk.Entry{})
		}
		ui.Spacer(c)
		if !a.browsingFolder() {
			if ui.Button(c, "返回目录").Disabled(busy).Clicked() {
				a.leaveSpecialView()
			}
		} else {
			if ui.SearchField(c, &a.localQuery).Width(193).MinWidth(120).Height(30).Placeholder("搜索此目录").
				Label("搜索此目录").Background(c.Theme().Background).Submitted() && !busy {
				a.searchFiles(a.localQuery, a.folder().ID, 0)
			}
		}
		if iconButton(c, "refresh", "刷新", 30, false, busy) {
			switch {
			case a.search != nil:
				a.searchFiles(a.search.keyword, a.search.scope, 0)
			case a.favorites != nil:
				a.browseFavorites(a.favorites.trail)
			default:
				a.browse(a.trail)
			}
		}
	})
}

func (a *desktopApp) fileMenu(menu *ui.Menu, entry disk.Entry) {
	if entry.IsDir {
		if menu.Item("打开文件夹").Chosen() {
			a.open(entry)
		}
	} else if menu.Item("下载").Chosen() {
		a.download(entry)
	}
	if a.search != nil && strings.HasPrefix(entry.ParentPath, "gns://") {
		if menu.Item("打开所在目录").Chosen() {
			a.openSearchFolder(disk.Entry{ID: entry.ParentPath, IsDir: true})
		}
	}
	if !a.browsingFolder() || len(a.trail) == 0 {
		return
	}
	if menu.Item("重命名").Chosen() {
		a.editName("重命名", entry)
	}
	if menu.Item("移动到…").Chosen() {
		a.editName("移动到", entry)
	}
	if menu.Item("删除").Danger().Chosen() {
		a.remove(entry)
	}
}

func (a *desktopApp) fileStatus(c *ui.Context, count int) {
	t := c.Theme()
	ui.Row(c).Height(33).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
		summary := fmt.Sprintf("%d 项", count)
		if s := a.search; s != nil {
			summary = fmt.Sprintf("已显示 %d / %d 项", count, s.total)
			if s.next > 0 && ui.Button(c, "加载更多").Height(25).Disabled(a.busy != "").Clicked() {
				a.searchFiles(s.keyword, s.scope, s.next)
			}
		}
		ui.Text(c, summary).FontSize(12).TextColor(t.TextMuted).SingleLine()
		ui.Spacer(c)
		if status := a.mountSummary(); status != "" {
			ui.Text(c, status).FontSize(12).TextColor(t.TextMuted).SingleLine()
		}
		if a.busy != "" {
			ui.Spinner(c).Size(14, 14)
			ui.Text(c, a.busy).FontSize(12).TextColor(t.TextMuted).SingleLine()
		} else if a.notice != "" {
			ui.Text(c, a.notice).FontSize(12).TextColor(t.Danger).SingleLine().Tooltip(a.notice)
		} else if a.status != "" {
			ui.Text(c, a.status).FontSize(12).TextColor(t.TextMuted).SingleLine()
		}
	})
}
