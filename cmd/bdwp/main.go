package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"

	"bdwp/disk"
	sessions "bdwp/internal/session"
	"bdwp/mount"
	"golang.org/x/term"
)

const usage = `用法
  bdwp login <学号或工号>
  bdwp login --cookie
  bdwp whoami
  bdwp ls [远程目录]
  bdwp upload [--name 文件名] 本地文件 远程目录
  bdwp download [--overwrite] 远程文件 本地文件
  bdwp mount [--remote 远程目录] [--read-only] [--cache-dir 路径] [--rclone 路径] 挂载点
  bdwp logout

远程路径从文档库名称开始，例如 '个人文档库/课程'。
也可以传入 ls 显示的 gns:// 文档 ID。ls 省略目录时列出文档库。
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bdwp:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprint(os.Stdout, usage)
		return err
	}
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var fromCookie, overwrite bool
	var name string
	var mountOpts mount.RunOptions
	minArgs, maxArgs := 0, 0
	switch command {
	case "login":
		flags.BoolVar(&fromCookie, "cookie", false, "从终端导入网页 refresh cookie")
		maxArgs = 1
	case "whoami", "logout":
	case "ls":
		maxArgs = 1
	case "upload":
		flags.StringVar(&name, "name", "", "远程文件名")
		minArgs, maxArgs = 2, 2
	case "download":
		flags.BoolVar(&overwrite, "overwrite", false, "覆盖本地目标文件")
		minArgs, maxArgs = 2, 2
	case "mount":
		flags.StringVar(&mountOpts.Remote, "remote", "", "只挂载指定文档库或子目录")
		flags.BoolVar(&mountOpts.ReadOnly, "read-only", false, "以只读方式挂载")
		flags.StringVar(&mountOpts.CacheDir, "cache-dir", "", "rclone 缓存的父目录")
		flags.StringVar(&mountOpts.Executable, "rclone", "rclone", "rclone 可执行文件")
		minArgs, maxArgs = 1, 1
	default:
		return fmt.Errorf("未知命令 %q，请运行 bdwp help", command)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() < minArgs || flags.NArg() > maxArgs || (command == "login" && fromCookie == (flags.NArg() == 1)) {
		return fmt.Errorf("%s 参数不正确，请运行 bdwp %s --help", command, command)
	}
	config, err := sessions.Path()
	if err != nil {
		return err
	}
	if command == "logout" {
		if err := sessions.Clear(ctx, config); err != nil {
			return err
		}
		fmt.Println("本地会话已清除")
		return nil
	}
	if command == "login" {
		return login(ctx, config, fromCookie, flags.Arg(0))
	}
	client, err := sessions.Connect(ctx, config)
	if errors.Is(err, sessions.ErrNoSession) {
		return errors.New("请先运行 bdwp login")
	}
	if err != nil {
		return err
	}
	switch command {
	case "whoami":
		user, err := client.WhoAmI(ctx)
		if err == nil {
			fmt.Printf("%s\t%s\n", user.Name, user.ID)
		}
		return err
	case "ls":
		entry, err := remoteEntry(ctx, client, flags.Arg(0), true)
		if err != nil {
			return err
		}
		return list(ctx, client, entry.ID)
	case "upload":
		return upload(ctx, client, flags.Arg(0), flags.Arg(1), name)
	case "download":
		return download(ctx, client, flags.Arg(0), flags.Arg(1), overwrite)
	case "mount":
		return mount.Run(ctx, client, flags.Arg(0), mountOpts)
	}
	return nil
}

func readSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		secret, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(secret), err
	}
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, (16<<10)+1)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	if len(line) > 16<<10 {
		return "", errors.New("输入过长")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func login(ctx context.Context, path string, fromCookie bool, username string) error {
	var session disk.Session
	var err error
	if fromCookie {
		fmt.Fprintln(os.Stderr, "请在官方网盘网页完成登录，再从该站点 Cookie 中复制 client.oauth2_refresh_token 的值。")
		fmt.Fprintln(os.Stderr, disk.LoginURL)
		token, err := readSecret("Refresh Cookie（输入不回显）: ")
		if err != nil {
			return err
		}
		session, err = disk.Refresh(ctx, strings.TrimSpace(token))
		if err != nil {
			return err
		}
	} else {
		password, err := readSecret("北大统一身份认证密码（输入不回显）: ")
		if err != nil {
			return err
		}
		var prompt disk.ChallengePrompt
		if term.IsTerminal(int(os.Stdin.Fd())) {
			prompt = promptIAAA
		}
		session, err = disk.LoginInteractive(ctx, username, password, prompt)
		if err != nil {
			return err
		}
	}
	user, err := disk.New(session.AccessToken).WhoAmI(ctx)
	if err != nil {
		return err
	}
	if err = sessions.Save(ctx, path, session.RefreshToken); err != nil {
		return err
	}
	fmt.Printf("已登录 %s\n", user.Name)
	return nil
}

func promptIAAA(ctx context.Context, challenge disk.LoginChallenge) (string, error) {
	if challenge.Message != "" {
		fmt.Fprintln(os.Stderr, "IAAA："+challenge.Message)
	}
	if len(challenge.Image) > 0 {
		file, err := os.CreateTemp("", "bdwp-iaaa-*"+challenge.ImageSuffix)
		if err != nil {
			return "", err
		}
		defer os.Remove(file.Name())
		_, writeErr := file.Write(challenge.Image)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return "", err
		}
		fmt.Fprintln(os.Stderr, "请查看验证码图片", file.Name())
		var opener *exec.Cmd
		switch runtime.GOOS {
		case "windows":
			opener = exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", file.Name())
		case "darwin":
			opener = exec.CommandContext(ctx, "open", file.Name())
		case "linux":
			opener = exec.CommandContext(ctx, "xdg-open", file.Name())
		}
		if opener != nil && opener.Start() == nil {
			go opener.Wait()
		}
	}
	return readSecret(fmt.Sprintf("请输入%s（输入不回显）: ", challenge.Kind))
}

func list(ctx context.Context, client *disk.Client, id string) error {
	entries, err := client.List(ctx, id)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(table, "类型\t字节\t名称\t文档 ID")
	for _, entry := range entries {
		kind := "文件"
		if entry.IsDir {
			kind = "目录"
		}
		id := entry.ID
		if id != "" && !strings.HasPrefix(id, "gns://") {
			id = "gns://" + id
		}
		fmt.Fprintf(table, "%s\t%d\t%q\t%s\n", kind, entry.Size, entry.Name, id)
	}
	return table.Flush()
}

func remoteEntry(ctx context.Context, client *disk.Client, path string, expectDir bool) (disk.Entry, error) {
	if strings.HasPrefix(path, "gns://") && len(path) > len("gns://") {
		return disk.Entry{ID: path, IsDir: expectDir}, nil
	}
	entry, err := client.Resolve(ctx, path)
	if err != nil {
		return disk.Entry{}, err
	}
	if entry.IsDir != expectDir {
		return disk.Entry{}, fmt.Errorf("远程路径类型不符 %q", path)
	}
	return entry, nil
}

func upload(ctx context.Context, client *disk.Client, local, remote, name string) error {
	src, err := os.Open(local)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("上传源必须是普通文件")
	}
	if name == "" {
		name = info.Name()
	}
	dir, err := remoteEntry(ctx, client, remote, true)
	if err != nil {
		return err
	}
	result, err := client.Upload(ctx, src, disk.UploadOptions{
		ParentID: dir.ID, Name: name, Size: info.Size(), ModTime: info.ModTime(),
	})
	if err == nil {
		fmt.Printf("已上传 %q\t%s\t%d 字节\n", result.Name, result.ID, result.Size)
	}
	return err
}

func download(ctx context.Context, client *disk.Client, remote, local string, overwrite bool) error {
	if !overwrite {
		if _, err := os.Lstat(local); err == nil {
			return fmt.Errorf("目标文件已存在 %q，使用 --overwrite 覆盖", local)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	entry, err := remoteEntry(ctx, client, remote, false)
	if err != nil {
		return err
	}
	if entry.Name == "" {
		entry.Name = filepath.Base(local)
	}
	dst, err := os.CreateTemp(filepath.Dir(local), ".bdwp-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(dst.Name())
	transferErr := client.Download(ctx, entry, dst)
	if err = errors.Join(transferErr, dst.Close()); err != nil {
		return err
	}
	if overwrite {
		err = os.Rename(dst.Name(), local)
	} else {
		err = os.Link(dst.Name(), local)
	}
	if err == nil {
		fmt.Printf("已下载 %q\n", local)
	}
	return err
}
