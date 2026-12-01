package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"bdwp/disk"
	"bdwp/internal/session"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type codePrompt struct {
	challenge disk.LoginChallenge
	bitmap    *ui.Bitmap
	answer    chan string
}

func (a *desktopApp) officialLogin() {
	if a.login != nil {
		a.login.Focus()
		return
	}
	if !mygo.WebViewAvailable() {
		a.nativeLogin = true
		a.notice = "系统 WebView 不可用，请用下方的账号登录。"
		return
	}

	webSession := mygo.NewEphemeralSession()
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "北京大学统一身份认证", Width: 980, Height: 690,
		MinWidth: 720, MinHeight: 550, Parent: a.window, Modal: true, Hidden: true,
		URL: "about:blank", Page: mygo.PageOptions{Session: webSession},
	})
	a.login, a.notice = win, ""
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Minute)
	win.OnClosed(func() {
		cancel()
		a.login = nil
	})
	page := win.Page()
	page.OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !officialLoginURL(e.URL) {
			e.PreventDefault()
		}
	})
	page.SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })
	if err := page.LoadURL(disk.LoginURL); err != nil {
		win.Close()
		a.nativeLogin = true
		a.notice = "无法打开官方登录窗口。"
		return
	}
	win.Show()
	go a.captureLogin(ctx, win, webSession)
}

func officialLoginURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "disk.pku.edu.cn", "iaaa.pku.edu.cn":
		return true
	default:
		return false
	}
}

func diskPortal(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && officialLoginURL(raw) && strings.EqualFold(u.Hostname(), "disk.pku.edu.cn") &&
		strings.HasPrefix(u.Path, "/anyshare/") && !strings.HasPrefix(u.Path, "/anyshare/oauth2/")
}

func (a *desktopApp) captureLogin(ctx context.Context, win *mygo.Window, web *mygo.Session) {
	poll := time.NewTicker(700 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				a.finishOfficial(win, nil, errors.New("登录窗口等待超时，请重新打开或使用账号登录。"))
			}
			return
		case <-poll.C:
			if !diskPortal(win.Page().URL()) {
				continue
			}
			token, err := readRefreshCookie(web)
			if err != nil {
				a.finishOfficial(win, nil, errors.New("无法读取官方登录窗口的会话，请使用账号登录。"))
				return
			}
			if token == "" {
				continue
			}
			credentials, err := disk.Refresh(ctx, token)
			if err != nil {
				a.finishOfficial(win, nil, err)
				return
			}
			update, err := a.adoptLogin(ctx, credentials)
			a.finishOfficial(win, update, err)
			return
		}
	}
}

func readRefreshCookie(web *mygo.Session) (string, error) {
	cookies, err := web.Cookies.List(mygo.CookieFilter{
		URL:  disk.Origin + "/anyshare/oauth2/login/refreshToken",
		Name: "client.oauth2_refresh_token",
	})
	if err != nil {
		return "", err
	}
	var best mygo.Cookie
	for _, cookie := range cookies {
		if cookie.Value != "" && (best.Value == "" || len(cookie.Path) > len(best.Path)) {
			best = cookie
		}
	}
	return best.Value, nil
}

func (a *desktopApp) finishOfficial(win *mygo.Window, update func(), err error) {
	a.window.Update(func() {
		if a.ctx.Err() != nil || a.login != win {
			return
		}
		win.Close()
		if update != nil {
			update()
		}
		if err != nil {
			a.nativeLogin, a.notice = true, err.Error()
		}
	})
}

func (a *desktopApp) adoptLogin(ctx context.Context, credentials disk.Session) (func(), error) {
	client, user, err := session.Adopt(ctx, a.storePath, credentials)
	if err != nil {
		return nil, err
	}
	return a.initialListing(ctx, client, user)
}

func (a *desktopApp) submitPassword() {
	user, password := strings.TrimSpace(a.username), a.password
	if a.busy != "" || user == "" || password == "" {
		return
	}
	a.password = ""
	ctx, cancel := context.WithCancel(a.ctx)
	a.authCancel = cancel
	a.work("正在验证账号…", func(context.Context) (func(), error) {
		defer cancel()
		credentials, err := disk.LoginInteractive(ctx, user, password, a.requestCode)
		password = ""
		var update func()
		if err == nil {
			update, err = a.adoptLogin(ctx, credentials)
		}
		return func() {
			a.authCancel, a.challenge, a.code = nil, nil, ""
			if update != nil {
				update()
			}
		}, err
	})
}

func (a *desktopApp) requestCode(ctx context.Context, challenge disk.LoginChallenge) (string, error) {
	prompt := &codePrompt{challenge: challenge, answer: make(chan string, 1)}
	if len(challenge.Image) > 0 {
		bitmap, err := ui.DecodeBitmap(challenge.Image)
		if err != nil {
			return "", errors.New("无法显示 IAAA 图片验证码")
		}
		prompt.bitmap = bitmap
	}
	a.window.Update(func() {
		if ctx.Err() == nil {
			a.challenge, a.code = prompt, ""
		}
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case answer := <-prompt.answer:
		return answer, nil
	}
}

func (a *desktopApp) submitCode() {
	value := strings.TrimSpace(a.code)
	if a.challenge == nil || value == "" {
		return
	}
	a.challenge.answer <- value
	a.challenge, a.code = nil, ""
}
