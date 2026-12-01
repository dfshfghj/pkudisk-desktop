package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type savedMount struct {
	UserID   string `json:"user_id"`
	Remote   string `json:"remote"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
	Enabled  bool   `json:"enabled"`
}

type preferences struct {
	MinimizeToTray bool         `json:"minimize_to_tray"`
	RclonePath     string       `json:"rclone_path,omitempty"`
	Mounts         []savedMount `json:"mounts,omitempty"`
}

func preferencesPath() (string, error) {
	base, err := os.UserConfigDir()
	return filepath.Join(base, "bdwp", "desktop.json"), err
}

func loadPreferences(name string) (preferences, error) {
	prefs := preferences{MinimizeToTray: true}
	data, err := os.ReadFile(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return prefs, nil
	case err != nil:
		return prefs, err
	}
	if err := json.Unmarshal(data, &prefs); err != nil {
		return preferences{MinimizeToTray: true}, fmt.Errorf("读取桌面设置：%w", err)
	}
	return prefs, nil
}

func writePreferences(name string, value preferences) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".desktop-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writer := json.NewEncoder(file)
	writer.SetIndent("", "  ")
	if err := errors.Join(writer.Encode(value), file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}

func (a *desktopApp) updatePreferences(next preferences) bool {
	if a.prefsErr != nil {
		a.settingsError = a.prefsErr.Error()
		return false
	}
	if err := writePreferences(a.prefsPath, next); err != nil {
		a.settingsError = "保存设置失败：" + err.Error()
		return false
	}
	a.prefs, a.settingsError = next, ""
	return true
}

func (a *desktopApp) saveMount(config savedMount) bool {
	return a.replaceMount(config, config.Target)
}

func (a *desktopApp) replaceMount(config savedMount, previousTarget string) bool {
	next := a.prefs
	next.Mounts = slices.Clone(next.Mounts)
	index := slices.IndexFunc(next.Mounts, func(item savedMount) bool {
		return item.UserID == config.UserID && mountTargetKey(item.Target) == mountTargetKey(previousTarget)
	})
	if index < 0 {
		next.Mounts = append(next.Mounts, config)
	} else {
		next.Mounts[index] = config
	}
	return a.updatePreferences(next)
}

func (a *desktopApp) removeMount(config savedMount) {
	next := a.prefs
	next.Mounts = slices.DeleteFunc(slices.Clone(next.Mounts), func(item savedMount) bool {
		return item.UserID == config.UserID && mountTargetKey(item.Target) == mountTargetKey(config.Target)
	})
	if a.updatePreferences(next) {
		delete(a.mountErrors, mountTargetKey(config.Target))
	}
}

func (m savedMount) sourceName() string {
	if strings.TrimSpace(m.Remote) == "" {
		return "全部文档库"
	}
	return m.Remote
}
