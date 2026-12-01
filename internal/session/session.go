// Package session manages the shared PKU Disk session for both entry points.
package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bdwp/disk"
)

var ErrNoSession = errors.New("请先登录北大网盘")

func Path() (string, error) {
	if explicit := os.Getenv("BDWP_SESSION_FILE"); explicit != "" {
		return filepath.Abs(explicit)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "bdwp", "refresh-token"), nil
}

func Save(ctx context.Context, path, token string) error {
	if token == "" {
		return errors.New("网盘未返回可保存的 refresh cookie")
	}
	unlock, err := lock(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	return save(path, token)
}

func Clear(ctx context.Context, path string) error {
	unlock, err := lock(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func save(path, token string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".refresh-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(token)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func Connect(ctx context.Context, path string) (*disk.Client, error) {
	refresh := func(ctx context.Context) (string, error) { return refreshAccess(ctx, path) }
	token, err := refresh(ctx)
	if err != nil {
		return nil, err
	}
	return disk.NewWithRefresh(token, refresh), nil
}

// Adopt verifies a newly obtained session before making it the shared login.
func Adopt(ctx context.Context, path string, current disk.Session) (*disk.Client, disk.User, error) {
	client := disk.NewWithRefresh(current.AccessToken, func(ctx context.Context) (string, error) {
		return refreshAccess(ctx, path)
	})
	// Verify the new access token without using a previously saved account.
	user, err := disk.New(current.AccessToken).WhoAmI(ctx)
	if err != nil {
		return nil, disk.User{}, err
	}
	if err := Save(ctx, path, current.RefreshToken); err != nil {
		return nil, disk.User{}, err
	}
	return client, user, nil
}

func refreshAccess(ctx context.Context, path string) (string, error) {
	unlock, err := lock(ctx, path)
	if err != nil {
		return "", err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoSession
	}
	if err != nil {
		return "", err
	}
	previous := strings.TrimSpace(string(data))
	current, err := disk.Refresh(ctx, previous)
	if err != nil {
		var api *disk.APIError
		if errors.As(err, &api) && api.SessionExpired() {
			return "", fmt.Errorf("登录已失效，请重新登录: %w", err)
		}
		return "", err
	}
	if current.RefreshToken != "" && current.RefreshToken != previous {
		if err := save(path, current.RefreshToken); err != nil {
			return "", err
		}
	}
	return current.AccessToken, nil
}

func lock(ctx context.Context, path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		locked, err := tryLock(file)
		if err != nil {
			file.Close()
			return nil, err
		}
		if locked {
			return func() { file.Close() }, nil
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
