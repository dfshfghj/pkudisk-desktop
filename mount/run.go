package mount

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"bdwp/disk"
)

type RunOptions struct {
	Remote, CacheDir, Executable string
	ReadOnly                     bool
	Managed                      bool
	Output                       io.Writer
	OnStarted                    func()
}

// Run mounts the selected cloud directory until rclone exits or ctx is cancelled.
func Run(ctx context.Context, client *disk.Client, target string, opts RunOptions) error {
	if opts.Executable == "" {
		opts.Executable = "rclone"
	}
	binary, err := exec.LookPath(opts.Executable)
	if err != nil {
		return fmt.Errorf("找不到 rclone，可用 --rclone 指定路径: %w", err)
	}
	if !(runtime.GOOS == "windows" && len(target) == 2 && filepath.VolumeName(target) == target) {
		target, err = filepath.Abs(target)
		if err != nil {
			return err
		}
	} else {
		target = strings.ToUpper(target)
	}
	root, err := client.Resolve(ctx, opts.Remote)
	if err != nil {
		return err
	}
	if !root.IsDir {
		return errors.New("挂载源必须是文档库或目录")
	}
	user, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	cacheRoot := opts.CacheDir
	if cacheRoot == "" {
		cacheRoot, err = os.UserCacheDir()
		if err != nil {
			return err
		}
		cacheRoot = filepath.Join(cacheRoot, "bdwp", "mount")
	}
	scope := sha256.Sum256([]byte(user.ID + "\x00" + root.ID + "\x00" + target))
	cacheDir := filepath.Join(cacheRoot, hex.EncodeToString(scope[:16]))
	cacheDir, err = filepath.Abs(cacheDir)
	if err != nil {
		return err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	credential := hex.EncodeToString(secret)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	gateway := &http.Server{
		Handler:           New(client, root, credential, opts.ReadOnly),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	defer gateway.Close()
	go gateway.Serve(listener)

	args := []string{"mount", "bdwp_mount:", target, "--config", os.DevNull,
		"--poll-interval", "0", "--dir-cache-time", "30s", "--cache-dir", cacheDir}
	if opts.ReadOnly {
		args = append(args, "--read-only")
	} else {
		args = append(args, "--vfs-cache-mode", "writes", "--vfs-write-back", "0s")
	}
	var control *rcloneControl
	if opts.Managed {
		control, err = newRcloneControl()
		if err != nil {
			return err
		}
		args = append(args, "--rc", "--rc-addr", control.addr)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	if opts.Output != nil {
		cmd.Stdout, cmd.Stderr = opts.Output, opts.Output
	} else {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	}
	cmd.WaitDelay = 45 * time.Second
	configureMountProcess(cmd, opts.Managed)
	const remotePrefix = "RCLONE_CONFIG_BDWP_MOUNT_"
	for _, item := range os.Environ() {
		name := strings.ToUpper(item)
		if !strings.HasPrefix(name, remotePrefix) && (!opts.Managed || !strings.HasPrefix(name, "RCLONE_RC")) {
			cmd.Env = append(cmd.Env, item)
		}
	}
	cmd.Env = append(cmd.Env, remotePrefix+"TYPE=webdav", remotePrefix+"URL=http://"+listener.Addr().String()+"/",
		remotePrefix+"VENDOR=other", remotePrefix+"BEARER_TOKEN="+credential, "NO_PROXY=127.0.0.1,localhost")
	if control != nil {
		cmd.Env = append(cmd.Env, "RCLONE_RC_USER=bdwp", "RCLONE_RC_PASS="+control.password)
		cmd.Cancel = control.stop
	} else {
		fmt.Fprintf(os.Stderr, "正在挂载到 %s，按 Ctrl+C 卸载\n", target)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 rclone mount: %w", err)
	}
	if opts.OnStarted != nil {
		opts.OnStarted()
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() == nil {
			return fmt.Errorf("rclone mount: %w", err)
		}
		if mountStoppedCleanly(err) || opts.Managed && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return nil
		}
		return fmt.Errorf("rclone 未正常退出。可用相同挂载参数重新启动以恢复待写缓存 %s: %w", cacheDir, err)
	}
	return nil
}
