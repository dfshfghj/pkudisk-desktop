package main

import (
	"path/filepath"
	"testing"

	"bdwp/disk"
	"github.com/egoist/mygo/ui"
)

func TestAvatarOpensSettings(t *testing.T) {
	app := &desktopApp{
		ctx: t.Context(), client: disk.New("mock"), selected: -1,
		user: disk.User{ID: "me", Name: "张三"}, quota: &disk.UserQuota{Used: 1 << 30, Allocated: 2 << 30},
	}
	app.prefs.Mounts = []savedMount{
		{UserID: "me", Target: "R:", ReadOnly: true}, {UserID: "other", Target: "Z:"},
	}
	view := ui.NewTester(app.view, 880, 560)
	avatar, ok := view.Find("张三")
	if !ok || avatar.X > 55 || avatar.Y < 480 || avatarInitial(app.user.Name) != "张" {
		t.Fatalf("avatar is not in the lower left: %+v", avatar)
	}
	if err := view.Click("张三"); err != nil {
		t.Fatal(err)
	}
	if err := view.Click("设置"); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"启动与托盘", "登录系统时启动北大网盘", "已用 1.0 GiB / 配额 2.0 GiB", "R:", "启用"} {
		if !view.HasText(label) {
			t.Errorf("settings is missing %q", label)
		}
	}
	if view.HasText("Z:") {
		t.Fatal("settings shows another account's mount")
	}
}

func TestPausedMountPersists(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config", "desktop.json")
	defaults, err := loadPreferences(file)
	if err != nil || !defaults.MinimizeToTray {
		t.Fatalf("first-run preferences: %+v, %v", defaults, err)
	}
	app := &desktopApp{
		prefs: defaults, prefsPath: file, mounts: make(map[string]*runningMount), mountErrors: make(map[string]string),
	}
	target := filepath.Join(t.TempDir(), "disk")
	config := savedMount{UserID: "alice", Remote: "personal/archive", Target: target, ReadOnly: true, Enabled: true}
	other := savedMount{UserID: "bob", Remote: "team", Target: target, Enabled: true}
	if !app.saveMount(config) || !app.saveMount(other) {
		t.Fatal(app.settingsError)
	}
	canceled := false
	active := &runningMount{config: config, cancel: func() { canceled = true }}
	app.mounts[mountTargetKey(target)] = active
	app.setMountEnabled(config, false)
	saved, err := loadPreferences(file)
	if err != nil || !active.stopping || !canceled || len(saved.Mounts) != 2 {
		t.Fatalf("pause was not saved and passed along: %+v, %v", saved, err)
	}
	config.Enabled = false
	if saved.Mounts[0] != config || saved.Mounts[1] != other {
		t.Fatalf("saving pause changed the source, mode or another user: %+v", saved.Mounts)
	}
}
