package main

import (
	"context"
	"errors"
	"log"
	"runtime"
	"slices"
	"strings"

	"bdwp/disk"
	"bdwp/internal/session"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type desktopApp struct {
	ctx                     context.Context
	window                  *mygo.Window
	login                   *mygo.Window
	storePath               string
	client                  *disk.Client
	user                    disk.User
	libraries               []disk.Entry
	groups                  []disk.LibraryGroup
	entries                 []disk.Entry
	trail                   []disk.Entry
	table                   ui.ListState
	selected                int
	sort                    ui.SortOrder
	children                map[string][]disk.Entry
	expanded                map[string]bool
	treeScroll              ui.ScrollState
	treeHidden              bool
	history                 [][]disk.Entry
	historyAt               int
	globalQuery, localQuery string
	search                  *activeSearch
	favorites               *favoriteListing

	busy, status, notice string
	action, input        string
	actionOpen           bool
	edit                 disk.Entry

	nativeLogin        bool
	username, password string
	authCancel         context.CancelFunc
	challenge          *codePrompt
	code               string

	tray                      *mygo.Tray
	trayError                 string
	quitting                  bool
	quitMountError            bool
	prefs                     preferences
	prefsPath                 string
	prefsErr                  error
	settingsOpen, openAtLogin bool
	settingsError             string
	rclonePathInput           string
	quota                     *disk.UserQuota
	quotaLoading              bool
	quotaError                string
	mountOpen, mountReadOnly  bool
	mountPoint, mountRemote   string
	editingMountTarget        string
	mountInputError           string
	mounts                    map[string]*runningMount
	mountErrors               map[string]string
}

func main() {
	mygo.App.SetName("北大网盘")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	path, err := session.Path()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prefsPath, prefsErr := preferencesPath()
	prefs := preferences{MinimizeToTray: true}
	if prefsErr == nil {
		prefs, prefsErr = loadPreferences(prefsPath)
	}
	app := &desktopApp{
		ctx: ctx, storePath: path, selected: -1, prefs: prefs, prefsPath: prefsPath, prefsErr: prefsErr,
		mounts: make(map[string]*runningMount), mountErrors: make(map[string]string),
	}
	mygo.App.OnSecondInstance(func(_ []string, _ string) { app.showWindow() })
	mygo.App.WhenReady(func() {
		if runtime.GOOS == "darwin" {
			if err := mygo.App.Dock.SetIcon(applicationIcon); err != nil {
				log.Print(err)
			}
		}
		app.installTray()
		app.window = mygo.NewWindow(mygo.WindowOptions{
			Title: "北大网盘", Width: 1180, Height: 760, MinWidth: 880, MinHeight: 560,
			TitleBarStyle: mygo.TitleBarHidden, TitleBarHeight: titleHeight,
			StateKey: "workspace", BackgroundColor: "#f3f3f4", Content: ui.View(app.view),
			Hidden: app.tray != nil && app.prefs.MinimizeToTray && mygo.App.WasOpenedAtLogin(),
		})
		if err := app.window.SetIcon(applicationIcon); err != nil {
			log.Print(err)
		}
		app.window.OnMinimize(func() {
			if app.tray != nil && app.prefs.MinimizeToTray && !app.quitting {
				app.window.Hide()
			}
		})
		app.window.OnClose(func(event *mygo.CloseEvent) {
			switch {
			case app.quitting:
				return
			case app.tray != nil && app.prefs.MinimizeToTray:
				event.PreventDefault()
				app.window.Hide()
			default:
				event.PreventDefault()
				mygo.App.Quit()
			}
		})
		mygo.App.OnBeforeQuit(func(event *mygo.QuitEvent) {
			app.quitting = true
			if len(app.mounts) > 0 {
				event.PreventDefault()
				app.stopAllMounts()
			}
		})
		mygo.App.OnActivate(func(hasVisibleWindows bool) {
			if !hasVisibleWindows {
				app.showWindow()
			}
		})
		app.restore()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func (a *desktopApp) work(label string, operation func(context.Context) (func(), error)) {
	if a.busy != "" || a.ctx.Err() != nil {
		return
	}
	a.busy, a.notice = label, ""
	go func() {
		update, err := operation(a.ctx)
		a.window.Update(func() {
			if a.ctx.Err() != nil {
				return
			}
			a.busy = ""
			if update != nil {
				update()
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				var api *disk.APIError
				if errors.As(err, &api) && api.SessionExpired() {
					a.client = nil
					a.resetQuota()
					a.stopAllMounts()
					a.notice = "会话已失效，请重新登录。"
				} else {
					a.notice = err.Error()
				}
			}
		})
	}()
}

func (a *desktopApp) restore() {
	a.work("正在连接网盘…", func(ctx context.Context) (func(), error) {
		client, err := session.Connect(ctx, a.storePath)
		if errors.Is(err, session.ErrNoSession) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		user, err := client.WhoAmI(ctx)
		if err != nil {
			return nil, err
		}
		return a.initialListing(ctx, client, user)
	})
}

func (a *desktopApp) initialListing(ctx context.Context, client *disk.Client, user disk.User) (func(), error) {
	libraries, err := client.List(ctx, "")
	if err != nil {
		return nil, err
	}
	groups, _ := client.LibraryGroups(ctx)
	var trail []disk.Entry
	entries := libraries
	for _, group := range groups {
		if group.ID == "user_doc_lib" && len(group.Entries) > 0 {
			personal := group.Entries[0]
			if contents, err := client.List(ctx, personal.ID); err == nil {
				trail, entries = []disk.Entry{personal}, contents
			}
			break
		}
	}
	return func() {
		a.client, a.user = client, user
		a.libraries, a.groups = libraries, groups
		a.children, a.expanded = make(map[string][]disk.Entry), make(map[string]bool)
		a.treeScroll = ui.ScrollState{}
		a.history, a.historyAt = [][]disk.Entry{nil}, 0
		a.showFolder(trail, entries)
		if len(trail) != 0 {
			a.addHistory(trail)
		}
		a.globalQuery = ""
		a.nativeLogin, a.password, a.status = false, "", ""
		a.resetQuota()
		if a.settingsOpen {
			a.refreshQuota()
		}
		a.restoreMounts()
	}, nil
}

func (a *desktopApp) folder() disk.Entry {
	if len(a.trail) == 0 {
		return disk.Entry{IsDir: true}
	}
	return a.trail[len(a.trail)-1]
}

func (a *desktopApp) browse(trail []disk.Entry) {
	a.loadFolder(trail, -1)
}

func (a *desktopApp) loadFolder(trail []disk.Entry, historyAt int) {
	if a.client == nil {
		return
	}
	trail = slices.Clone(trail)
	client := a.client
	id := ""
	if len(trail) > 0 {
		id = trail[len(trail)-1].ID
	}
	a.work("正在读取目录…", func(ctx context.Context) (func(), error) {
		entries, err := client.List(ctx, id)
		if err != nil {
			return nil, err
		}
		var groups []disk.LibraryGroup
		if id == "" {
			groups, _ = client.LibraryGroups(ctx)
		}
		return func() {
			a.showFolder(trail, entries)
			if historyAt >= 0 {
				a.historyAt = historyAt
			} else {
				a.addHistory(trail)
			}
			if id == "" {
				a.libraries, a.groups = entries, groups
			}
		}, nil
	})
}

func (a *desktopApp) open(entry disk.Entry) {
	if entry.IsDir {
		switch {
		case a.favorites != nil && a.favorites.categories[entry.ID] != "":
			category := a.favorites.categories[entry.ID]
			a.browseFavorites(append(slices.Clone(a.favorites.trail), favoriteCategory{id: category, name: entry.Name}))
		case a.search != nil || a.favorites != nil:
			a.openSearchFolder(entry)
		default:
			a.browse(append(slices.Clone(a.trail), entry))
		}
	} else {
		a.download(entry)
	}
}

func (a *desktopApp) signOut() {
	a.work("正在退出…", func(ctx context.Context) (func(), error) {
		if err := session.Clear(ctx, a.storePath); err != nil {
			return nil, err
		}
		return func() {
			a.client, a.entries, a.libraries, a.trail = nil, nil, nil, nil
			a.groups, a.search, a.history = nil, nil, nil
			a.favorites = nil
			a.resetQuota()
			clear(a.mountErrors)
			a.status = ""
		}, nil
	})
}

func libraryPath(trail []disk.Entry) string {
	names := make([]string, len(trail))
	for i, entry := range trail {
		names[i] = entry.Name
	}
	return strings.Join(names, "/")
}
