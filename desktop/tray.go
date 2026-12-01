package main

import (
	"runtime"

	"github.com/egoist/mygo"
)

func (a *desktopApp) installTray() {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "打开北大网盘", Click: func(*mygo.MenuItem, *mygo.Window) { a.showWindow() }},
		{Label: "设置", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.showWindow()
			a.window.Update(a.openSettings)
		}},
		{Type: mygo.MenuItemSeparator},
		{Label: "退出北大网盘", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
	options := mygo.TrayOptions{ID: "bdwp", Icon: applicationIcon, ToolTip: "北大网盘"}
	if runtime.GOOS != "windows" {
		options.Menu = menu
	}
	tray, err := mygo.NewTray(options)
	if err != nil {
		a.trayError = err.Error()
		return
	}
	a.tray = tray
	if runtime.GOOS == "windows" {
		tray.OnClick(a.showWindow)
		tray.OnRightClick(func() {
			tray.SetMenu(menu)
			tray.PopUpMenu()
			tray.SetMenu(nil)
		})
	}
}

func (a *desktopApp) showWindow() {
	if a.window == nil || a.quitting {
		return
	}
	a.window.Show()
	if a.window.IsMinimized() {
		a.window.Restore()
	}
	a.window.Focus()
}
