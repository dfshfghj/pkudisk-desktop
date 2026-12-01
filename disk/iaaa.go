package disk

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type ChallengeKind string

const (
	CaptchaCode ChallengeKind = "图片验证码"
	SMSCode     ChallengeKind = "短信验证码"
	EmailCode   ChallengeKind = "邮件验证码"
	OTPCode     ChallengeKind = "手机令牌（OTP）"
)

type LoginChallenge struct {
	Kind        ChallengeKind
	Message     string
	Image       []byte
	ImageSuffix string
}

type ChallengePrompt func(context.Context, LoginChallenge) (string, error)

type iaaaFlag bool

func (f *iaaaFlag) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "true", "1", `"true"`, `"1"`:
		*f = true
	case "false", "0", `"false"`, `"0"`, `""`, "null":
		*f = false
	default:
		return errors.New("无效的 IAAA 状态值")
	}
	return nil
}

type iaaaResult struct {
	Success  bool     `json:"success"`
	Token    string   `json:"token"`
	Message  string   `json:"message"`
	ShowCode iaaaFlag `json:"showCode"`
	Errors   struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
	} `json:"errors"`
}

func iaaaText(value string) string {
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value))
	runes := []rune(value)
	if len(runes) > 240 {
		return string(runes[:240])
	}
	return value
}

func (r iaaaResult) detail() string {
	if message := iaaaText(r.Errors.Msg); message != "" {
		return message
	}
	return iaaaText(r.Message)
}

func (r iaaaResult) failure() error {
	message := r.detail()
	if message == "" {
		message = "认证未通过"
	}
	if code := iaaaText(r.Errors.Code); code != "" {
		return fmt.Errorf("IAAA 登录失败（%s）：%s", code, message)
	}
	return fmt.Errorf("IAAA 登录失败：%s", message)
}

type iaaaBrowser struct {
	client     *http.Client
	base, page string
}

func (b iaaaBrowser) request(ctx context.Context, method, target string, form url.Values) ([]byte, error) {
	res, err := requestAuth(ctx, b.client, method, b.base+target, form, "IAAA "+strings.SplitN(target, "?", 2)[0], b.page)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &APIError{Operation: "IAAA " + strings.SplitN(target, "?", 2)[0], Status: res.StatusCode}
	}
	return readLimited(res.Body, 1<<20)
}

func (b iaaaBrowser) json(ctx context.Context, method, target string, form url.Values, result any) error {
	data, err := b.request(ctx, method, target, form)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("IAAA %s 返回了无效的 JSON", strings.SplitN(target, "?", 2)[0])
	}
	return nil
}

func (b iaaaBrowser) key(ctx context.Context) (*rsa.PublicKey, string, error) {
	var data struct {
		Success bool
		Key     string
		Version string
	}
	if err := b.json(ctx, http.MethodGet, "/iaaa/getPublicKey.do", nil, &data); err != nil {
		return nil, "", err
	}
	pemKey, _ := pem.Decode([]byte(data.Key))
	if !data.Success || pemKey == nil || data.Version == "" {
		return nil, "", errors.New("IAAA 未返回登录用的 RSA 公钥或版本")
	}
	key, err := x509.ParsePKIXPublicKey(pemKey.Bytes)
	if err != nil {
		return nil, "", errors.New("IAAA 返回的登录公钥无法解析")
	}
	rsaKey, ok := key.(*rsa.PublicKey)
	if !ok {
		return nil, "", errors.New("IAAA 登录公钥不是 RSA 公钥")
	}
	return rsaKey, data.Version, nil
}

func iaaaNonce() string { return strconv.FormatInt(time.Now().UnixNano(), 10) }

func challengeInput(ctx context.Context, prompt ChallengePrompt, challenge LoginChallenge) (string, error) {
	if prompt == nil {
		return "", fmt.Errorf("IAAA 要求输入%s，请在交互终端运行 bdwp login", challenge.Kind)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	answer, err := prompt(ctx, challenge)
	if err != nil {
		return "", err
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return "", fmt.Errorf("未输入%s，已停止登录", challenge.Kind)
	}
	return answer, nil
}

func (b iaaaBrowser) captcha(ctx context.Context, prompt ChallengePrompt, message string) (string, error) {
	challenge := LoginChallenge{Kind: CaptchaCode, Message: message}
	if prompt == nil {
		return challengeInput(ctx, nil, challenge)
	}
	image, err := b.request(ctx, http.MethodGet, "/iaaa/servlet/DrawServlet?Rand="+iaaaNonce(), nil)
	if err != nil {
		return "", err
	}
	switch http.DetectContentType(image) {
	case "image/jpeg":
		challenge.ImageSuffix = ".jpg"
	case "image/png":
		challenge.ImageSuffix = ".png"
	case "image/gif":
		challenge.ImageSuffix = ".gif"
	default:
		return "", errors.New("IAAA 未返回有效的验证码图片")
	}
	challenge.Image = image
	return challengeInput(ctx, prompt, challenge)
}

func (b iaaaBrowser) sendCode(ctx context.Context, query string) (string, error) {
	var result struct {
		iaaaResult
		MobileMask string `json:"mobileMask"`
	}
	if err := b.json(ctx, http.MethodGet, "/iaaa/sendSMSCode.do?"+query, nil, &result); err != nil {
		return "", err
	}
	if !result.Success {
		return "", fmt.Errorf("IAAA 发送验证码失败：%s", result.detail())
	}
	if mask := iaaaText(result.MobileMask); mask != "" {
		return "验证码已发送至 " + mask, nil
	}
	return "验证码已发送", nil
}

func (a authEndpoints) authorizeIAAA(ctx context.Context, username, password, callback string, prompt ChallengePrompt) (string, error) {
	origin, _ := url.Parse(a.iaaa)
	base := origin.Scheme + "://" + origin.Host
	page := base + "/iaaa/oauth.jsp"
	b := iaaaBrowser{a.browser(false), base, page}
	const app = "anyshare"
	pageForm := url.Values{"appID": {app}, "appName": {"北京大学网盘"}, "redirectUrl": {callback}}
	if _, err := b.request(ctx, http.MethodPost, "/iaaa/oauth.jsp", pageForm); err != nil {
		return "", err
	}
	key, version, err := b.key(ctx)
	if err != nil {
		return "", err
	}
	policyQuery := func() string {
		return (url.Values{"userName": {username}, "appId": {app}, "_rand": {iaaaNonce()}}).Encode()
	}
	var captchaPolicy struct{ Success bool }
	if err := b.json(ctx, http.MethodGet, "/iaaa/isShowCode.do", nil, &captchaPolicy); err != nil {
		return "", err
	}
	var mobile struct {
		iaaaResult
		IsMobileAuthen iaaaFlag
		AuthenMode     string
		EmailSuitable  iaaaFlag
		IsBind         *bool
	}
	if err := b.json(ctx, http.MethodGet, "/iaaa/isMobileAuthen.do?"+policyQuery(), nil, &mobile); err != nil {
		return "", err
	}
	requireCaptcha := captchaPolicy.Success || bool(mobile.ShowCode)
	codeKind := SMSCode
	if mobile.EmailSuitable {
		codeKind = EmailCode
	}
	var next ChallengeKind
	if mobile.Success && bool(mobile.IsMobileAuthen) {
		switch mobile.AuthenMode {
		case "SMS":
			next = codeKind
		case "OTP":
			if mobile.IsBind != nil && !*mobile.IsBind {
				return "", errors.New("IAAA 要求手机令牌，请先在北京大学 App 绑定手机令牌")
			}
			next = OTPCode
		default:
			return "", errors.New("IAAA 要求网页登录以完成当前二次认证")
		}
	}
	form := url.Values{"appid": {app}, "userName": {username}, "keyVersion": {version},
		"randCode": {""}, "smsCode": {""}, "otpCode": {""}, "remTrustChk": {"false"}, "redirUrl": {callback}}
	sentCode := false
	var result iaaaResult
	for range 4 {
		message := result.detail()
		if next != "" {
			if (next == SMSCode || next == EmailCode) && !sentCode && prompt != nil {
				sent, err := b.sendCode(ctx, policyQuery())
				if err != nil {
					return "", err
				}
				sentCode = true
				message = sent
			}
			answer, err := challengeInput(ctx, prompt, LoginChallenge{Kind: next, Message: message})
			if err != nil {
				return "", err
			}
			if next == OTPCode {
				form.Set("otpCode", answer)
			} else {
				form.Set("smsCode", answer)
			}
		}
		if requireCaptcha {
			answer, err := b.captcha(ctx, prompt, message)
			if err != nil {
				return "", err
			}
			form.Set("randCode", answer)
		}
		ciphertext, err := rsa.EncryptPKCS1v15(rand.Reader, key, []byte(password))
		if err != nil {
			return "", errors.New("无法用 IAAA 公钥加密密码")
		}
		form.Set("password", base64.StdEncoding.EncodeToString(ciphertext))
		result = iaaaResult{}
		if err := b.json(ctx, http.MethodPost, "/iaaa/oauthlogin.do", form, &result); err != nil {
			return "", err
		}
		if result.Success {
			if result.Token == "" {
				return "", errors.New("IAAA 登录响应缺少授权令牌")
			}
			return result.Token, nil
		}
		next = ""
		if strings.Contains(result.detail(), "次数过多") {
			return "", result.failure()
		}
		switch result.Errors.Code {
		case "E02":
			return "", fmt.Errorf("%w。请在 IAAA 网页激活账号", result.failure())
		case "E03":
			requireCaptcha = true
		case "E04":
			next = codeKind
		case "E05":
			next = OTPCode
		default:
			if !result.ShowCode || form.Get("randCode") != "" {
				return "", result.failure()
			}
			requireCaptcha = true
		}
	}
	return "", result.failure()
}
