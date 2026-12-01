package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	"bdwp/disk"
	"github.com/egoist/mygo/ui"
)

type activeSearch struct {
	keyword, scope string
	rows           []disk.Entry
	total, next    int
}

type favoriteCategory struct{ id, name string }

type favoriteListing struct {
	trail      []favoriteCategory
	rows       []disk.Entry
	categories map[string]string
}

func (a *desktopApp) resetTable() {
	a.selected, a.table = -1, ui.ListState{}
}

func (a *desktopApp) showFolder(trail, entries []disk.Entry) {
	a.trail, a.entries, a.search, a.favorites = trail, entries, nil, nil
	a.localQuery, a.status = "", ""
	a.resetTable()
	for i, node := range trail {
		key := folderKey(node)
		a.expanded[key] = true
		if i+1 == len(trail) {
			a.children[key] = folders(entries)
		}
	}
}

func (a *desktopApp) addHistory(trail []disk.Entry) {
	if len(a.history) != 0 && slices.EqualFunc(a.history[a.historyAt], trail, sameFolder) {
		return
	}
	a.history = append(a.history[:min(len(a.history), a.historyAt+1)], trail)
	a.historyAt = len(a.history) - 1
}

func sameFolder(left, right disk.Entry) bool {
	return folderKey(left) == folderKey(right)
}

func folderKey(entry disk.Entry) string { return strings.TrimPrefix(entry.ID, "gns://") }

func folders(entries []disk.Entry) []disk.Entry {
	out := make([]disk.Entry, 0)
	for _, entry := range entries {
		if entry.IsDir {
			out = append(out, entry)
		}
	}
	return out
}

func (a *desktopApp) toggleFolder(entry disk.Entry) {
	key := folderKey(entry)
	if a.expanded[key] {
		a.expanded[key] = false
		return
	}
	if _, cached := a.children[key]; cached {
		a.expanded[key] = true
		return
	}
	client := a.client
	a.work("正在展开目录…", func(ctx context.Context) (func(), error) {
		entries, err := client.List(ctx, entry.ID)
		if err != nil {
			return nil, err
		}
		return func() {
			a.children[key] = folders(entries)
			a.expanded[key] = true
		}, nil
	})
}

func (a *desktopApp) searchFiles(keyword, scope string, start int) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		a.clearSearch()
		return
	}
	client, current := a.client, a.search
	a.work("正在搜索…", func(ctx context.Context) (func(), error) {
		page, err := client.Search(ctx, keyword, scope, start)
		if err != nil {
			return nil, err
		}
		return func() {
			if start != 0 && current != nil {
				seen := make(map[string]bool, len(current.rows))
				for _, entry := range current.rows {
					seen[entry.ID] = true
				}
				for _, entry := range page.Entries {
					if !seen[entry.ID] {
						current.rows = append(current.rows, entry)
						seen[entry.ID] = true
					}
				}
				current.total, current.next = page.Total, page.Next
			} else {
				a.search = &activeSearch{keyword: keyword, scope: scope, rows: page.Entries, total: page.Total, next: page.Next}
				a.favorites = nil
				a.status = ""
				a.resetTable()
			}
		}, nil
	})
}

func (a *desktopApp) clearSearch() {
	if a.search != nil {
		a.search = nil
		a.globalQuery, a.localQuery = "", ""
		a.resetTable()
	}
}

func (a *desktopApp) browsingFolder() bool { return a.search == nil && a.favorites == nil }

func (a *desktopApp) browseFavorites(trail []favoriteCategory) {
	client := a.client
	category := ""
	if len(trail) > 0 {
		category = trail[len(trail)-1].id
	}
	a.work("正在读取收藏夹…", func(ctx context.Context) (func(), error) {
		entries, err := client.Favorites(ctx, category)
		if err != nil {
			return nil, err
		}
		list := &favoriteListing{trail: trail, categories: make(map[string]string)}
		for _, entry := range entries {
			list.rows = append(list.rows, entry.Entry)
			if entry.Category != "" {
				list.categories[entry.Entry.ID] = entry.Category
			}
		}
		return func() {
			a.favorites, a.search = list, nil
			a.status = ""
			a.resetTable()
		}, nil
	})
}

func (a *desktopApp) leaveSpecialView() {
	if a.favorites != nil {
		a.favorites = nil
		a.resetTable()
	} else {
		a.clearSearch()
	}
}

func (a *desktopApp) resultLocation(parent string) string {
	if !strings.HasPrefix(parent, "gns://") {
		return parent
	}
	ids := strings.Split(strings.TrimPrefix(parent, "gns://"), "/")
	nodes := a.libraries
	var names []string
	for i := range ids {
		key := strings.Join(ids[:i+1], "/")
		j := slices.IndexFunc(nodes, func(n disk.Entry) bool { return folderKey(n) == key })
		if j < 0 {
			if len(names) > 0 {
				names = append(names, "…")
			}
			break
		}
		names = append(names, nodes[j].Name)
		nodes = a.children[key]
	}
	return strings.Join(names, " / ")
}

func (a *desktopApp) openSearchFolder(target disk.Entry) {
	client := a.client
	missing := make(map[string]bool)
	ids := strings.Split(folderKey(target), "/")
	for i := 1; i < len(ids); i++ {
		key := strings.Join(ids[:i], "/")
		_, loaded := a.children[key]
		missing[key] = !loaded
	}
	a.work("正在定位目录…", func(ctx context.Context) (func(), error) {
		path, err := client.NamePath(ctx, target.ID)
		if err != nil {
			return nil, err
		}
		names := strings.Split(path, "/")
		if path == "" || len(names) != len(ids) {
			return nil, errors.New("无法定位搜索结果的文档库路径")
		}
		trail := make([]disk.Entry, len(names))
		for i, name := range names {
			trail[i] = disk.Entry{ID: "gns://" + strings.Join(ids[:i+1], "/"), Name: name, IsDir: true}
		}
		entries, err := client.List(ctx, target.ID)
		if err != nil {
			return nil, err
		}
		ancestors := make(map[string][]disk.Entry)
		for _, entry := range trail[:len(trail)-1] {
			key := folderKey(entry)
			if missing[key] {
				if siblings, err := client.List(ctx, entry.ID); err == nil {
					ancestors[key] = folders(siblings)
				}
			}
		}
		return func() {
			for key, entries := range ancestors {
				a.children[key] = entries
			}
			a.showFolder(trail, entries)
			a.addHistory(trail)
		}, nil
	})
}
