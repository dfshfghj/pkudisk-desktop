package disk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	LoginURL      = Origin + "/anyshare/oauth2/login?lang=zh-cn&redirect=%2Fanyshare%2Fzh-cn%2Fhomepage"
	accessCookie  = "client.oauth2_token"
	refreshCookie = "client.oauth2_refresh_token"
)

type Session struct {
	AccessToken  string
	RefreshToken string
}

type authEndpoints struct{ disk, iaaa string }

var pkuAuth = authEndpoints{Origin, "https://iaaa.pku.edu.cn/iaaa/oauthlogin.do"}

// Login signs in through PKU IAAA and exchanges its one-time token for a disk session.
func Login(ctx context.Context, username, password string) (Session, error) {
	return LoginInteractive(ctx, username, password, nil)
}

// LoginInteractive obtains any required verification codes from prompt.
func LoginInteractive(ctx context.Context, username, password string, prompt ChallengePrompt) (Session, error) {
	return pkuAuth.login(ctx, username, password, prompt)
}

// Refresh exchanges a PKU Disk refresh cookie for a new access token.
func Refresh(ctx context.Context, refreshToken string) (Session, error) {
	return pkuAuth.refresh(ctx, refreshToken)
}

func (a authEndpoints) browser(follow bool) *http.Client {
	jar, _ := cookiejar.New(nil)
	origin, _ := url.Parse(a.disk)
	return &http.Client{Jar: jar, Timeout: 45 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !follow || !sameOrigin(req.URL, origin) {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("too many login redirects")
		}
		return nil
	}}
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return a.User == nil && a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func requestAuth(ctx context.Context, client *http.Client, method, target string, form url.Values, operation, referer string) (*http.Response, error) {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid request", operation)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	res, err := client.Do(req)
	if err != nil {
		// The URL can contain a one-time token. url.Error also includes that URL.
		var httpErr *url.Error
		if errors.As(err, &httpErr) {
			err = httpErr.Err
		}
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	return res, nil
}

func (a authEndpoints) login(ctx context.Context, username, password string, prompt ChallengePrompt) (Session, error) {
	var session Session
	if username == "" || password == "" {
		return session, errors.New("IAAA requires a username and password")
	}
	client := a.browser(true)
	start := a.disk + strings.TrimPrefix(LoginURL, Origin)
	res, err := requestAuth(ctx, client, http.MethodGet, start, nil, "start PKU Disk login", "")
	if err != nil {
		return session, err
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return session, &APIError{Operation: "start PKU Disk login", Status: res.StatusCode}
	}
	callback, _ := url.Parse(a.disk + "/oauth2/signin")
	if challenge := res.Request.URL.Query().Get("login_challenge"); challenge != "" {
		cookie := &http.Cookie{Name: "login_challenge", Value: challenge, Path: "/", Secure: callback.Scheme == "https"}
		if cookie.Valid() != nil {
			return session, errors.New("网盘返回了无效的登录会话")
		}
		client.Jar.SetCookies(callback, []*http.Cookie{cookie})
	}
	token, err := a.authorizeIAAA(ctx, username, password, callback.String(), prompt)
	if err != nil {
		return session, err
	}
	query := url.Values{"token": {token}, "_rand": {strconv.FormatInt(time.Now().UnixMilli(), 10)}}
	res, err = requestAuth(ctx, client, http.MethodGet, callback.String()+"?"+query.Encode(), nil, "exchange IAAA token", "")
	if err != nil {
		return session, err
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return session, &APIError{Operation: "exchange IAAA token", Status: res.StatusCode}
	}
	session = a.cookies(client, res)
	if session.AccessToken == "" {
		return Session{}, errors.New("PKU Disk did not set an access token")
	}
	return session, nil
}

func (a authEndpoints) refresh(ctx context.Context, token string) (Session, error) {
	cookie := &http.Cookie{Name: refreshCookie, Value: token, Path: "/"}
	if token == "" || cookie.Valid() != nil {
		return Session{}, errors.New("invalid PKU Disk refresh cookie")
	}
	for _, endpoint := range []string{"/anyshare/oauth2/login/refreshToken", "/oauth2/login/refreshToken"} {
		client := a.browser(false)
		origin, _ := url.Parse(a.disk)
		client.Jar.SetCookies(origin, []*http.Cookie{cookie})
		res, err := requestAuth(ctx, client, http.MethodGet, a.disk+endpoint, nil, "refresh PKU Disk session", "")
		if err != nil {
			return Session{}, err
		}
		data, readErr := readLimited(res.Body, 1<<20)
		res.Body.Close()
		if readErr != nil {
			return Session{}, readErr
		}
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed {
			continue
		}
		session := a.cookies(client, res)
		if res.StatusCode >= 300 && res.StatusCode < 400 && session.AccessToken != "" {
			return session, nil
		}
		if err := responseError("refresh PKU Disk session", res.StatusCode, data); err != nil {
			return Session{}, err
		}
		if session.AccessToken == "" {
			continue
		}
		return session, nil
	}
	return Session{}, errors.New("refresh did not return a PKU Disk access token; run login again")
}

func (a authEndpoints) cookies(client *http.Client, response *http.Response) Session {
	var session Session
	for _, path := range []string{"/", "/anyshare/", "/oauth2/", "/anyshare/zh-cn/homepage", "/oauth2/login/refreshToken", response.Request.URL.Path} {
		target, _ := url.Parse(a.disk + path)
		for _, cookie := range client.Jar.Cookies(target) {
			switch cookie.Name {
			case accessCookie:
				session.AccessToken = cookie.Value
			case refreshCookie:
				session.RefreshToken = cookie.Value
			}
		}
	}
	// A refresh response can rotate a cookie on a narrower path than the
	// cookie we supplied. Prefer the explicit update over the old jar entry.
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 || !cookie.Expires.IsZero() && cookie.Expires.Before(time.Now()) {
			continue
		}
		switch cookie.Name {
		case accessCookie:
			session.AccessToken = cookie.Value
		case refreshCookie:
			session.RefreshToken = cookie.Value
		}
	}
	return session
}
