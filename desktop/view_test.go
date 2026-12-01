package main

import (
	"fmt"
	"testing"
	"time"

	"bdwp/disk"
	"github.com/egoist/mygo/ui"
)

func TestWorkspaceScrollsTreeAndFilesIndependently(t *testing.T) {
	app := &desktopApp{ctx: t.Context(), client: disk.New("mock-session"), selected: -1}
	for i := range 100 {
		app.libraries = append(app.libraries, disk.Entry{
			ID: fmt.Sprintf("library-%03d", i), Name: fmt.Sprintf("Library %03d", i), IsDir: true,
		})
		app.entries = append(app.entries, disk.Entry{
			ID: fmt.Sprintf("file-%03d", i), Name: fmt.Sprintf("File %03d.txt", i),
		})
	}
	view := ui.NewTester(app.view, 880, 560)
	view.Wheel(130, 240, 0, 3000)
	view.Advance(time.Second)
	if app.treeScroll.Y <= 0 {
		t.Fatal("mouse wheel did not scroll the document tree")
	}
	if !view.HasText("File 000.txt") {
		t.Fatal("scrolling the document tree also scrolled the file list")
	}
	treePosition := app.treeScroll.Y
	view.Scroll(490, 280, 0, 5000)
	if !view.HasText("File 099.txt") {
		t.Fatal("touchpad scroll could not reach the final file")
	}
	if app.treeScroll.Y != treePosition {
		t.Fatal("scrolling the file list also scrolled the document tree")
	}
}

func TestTitleBarClearsNativeControls(t *testing.T) {
	app := &desktopApp{ctx: t.Context(), client: disk.New("mock-session"), selected: -1}
	view := ui.NewTester(app.view, 880, 560)
	for _, bar := range []ui.TitleBar{
		{Height: 56, Left: 78, Bottom: 30},
		{Height: 56, Right: 138, Bottom: 56},
		{Height: 56, Left: 102, Bottom: 56},
	} {
		view.SetTitleBar(bar)
		brand, ok := view.Find("北大网盘")
		if !ok || brand.X <= bar.Left {
			t.Fatalf("brand overlaps native controls: %+v, title bar %+v", brand, bar)
		}
		search, ok := view.Find("全盘搜索")
		if !ok || search.X <= bar.Left || search.X+search.W > 880-bar.Right {
			t.Fatalf("search overlaps native controls: %+v, title bar %+v", search, bar)
		}
	}
}

func TestNativeWorkspace(t *testing.T) {
	library := disk.Entry{ID: "library", Name: "个人文档库", IsDir: true}
	app := &desktopApp{
		ctx: t.Context(), client: disk.New("mock-session"), selected: -1,
		libraries: []disk.Entry{library}, trail: []disk.Entry{library},
		entries: []disk.Entry{
			{ID: "dir", Name: "课程", IsDir: true},
			{ID: "file", Name: "讲义.pdf", Size: 512},
		},
	}
	view := ui.NewTester(app.view, 1180, 760)
	for _, label := range []string{"个人文档库", "课程", "讲义.pdf", "上传文件", "挂载"} {
		if !view.HasText(label) {
			t.Errorf("workspace is missing %q", label)
		}
	}
}

func TestNativeLoginFallback(t *testing.T) {
	app := &desktopApp{ctx: t.Context(), selected: -1}
	view := ui.NewTester(app.view, 950, 650)
	if !view.HasText("打开官方登录窗口") {
		t.Fatal("official login is not visible")
	}
	if err := view.Click("使用账号和密码"); err != nil {
		t.Fatal(err)
	}
	if !app.nativeLogin || !view.HasText("密码") {
		t.Fatal("native login was not displayed")
	}
}

func TestOfficialLoginNavigation(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://iaaa.pku.edu.cn/iaaa/oauth.jsp":     true,
		"https://disk.pku.edu.cn:443/oauth2/signin":  true,
		"https://iaaa.pku.edu.cn.example/iaaa/oauth": false,
		"https://user@iaaa.pku.edu.cn/iaaa/oauth":    false,
		"http://disk.pku.edu.cn/anyshare/":           false,
		"https://disk.pku.edu.cn:8443/anyshare/":     false,
	} {
		if got := officialLoginURL(raw); got != want {
			t.Errorf("navigation policy for %q = %t", raw, got)
		}
	}
	if diskPortal(disk.LoginURL) || !diskPortal(disk.Origin+"/anyshare/zh-cn/homepage") {
		t.Fatal("portal landing check accepts the login page")
	}
}
