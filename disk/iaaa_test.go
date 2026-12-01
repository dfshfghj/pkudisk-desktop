package disk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func mockIAAA(t *testing.T, custom func(http.ResponseWriter, *http.Request) bool, login http.HandlerFunc) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/iaaa/oauth.jsp" {
			session, err := r.Cookie("JSESSIONID")
			check(t, err == nil && session.Value == "iaaa", "IAAA session cookie missing for %s", r.URL.Path)
		}
		if custom != nil && custom(w, r) {
			return
		}
		switch r.URL.Path {
		case "/iaaa/oauth.jsp":
			check(t, r.Method == http.MethodPost && r.FormValue("appID") == "anyshare" &&
				strings.HasSuffix(r.FormValue("redirectUrl"), "/oauth2/signin"), "incorrect application login form")
			http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "iaaa", Path: "/iaaa"})
		case "/iaaa/getPublicKey.do":
			sendJSON(w, map[string]any{"success": true, "key": cert, "version": "key-1"})
		case "/iaaa/isShowCode.do":
			sendJSON(w, map[string]bool{"success": false})
		case "/iaaa/isMobileAuthen.do":
			check(t, r.URL.Query().Get("appId") == "anyshare" && r.URL.Query().Get("userName") == "user", "missing mobile policy query")
			sendJSON(w, map[string]bool{"success": true, "isMobileAuthen": false})
		case "/iaaa/oauthlogin.do":
			check(t, r.Method == http.MethodPost && r.Header.Get("X-Requested-With") == "XMLHttpRequest", "incorrect login HTTP request")
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			check(t, r.Form.Get("keyVersion") == "key-1" && r.Form.Get("remTrustChk") == "false" &&
				r.Form.Get("appid") == "anyshare" && r.Form.Get("userName") == "user", "incorrect IAAA form metadata")
			check(t, r.Form.Has("smsCode") && r.Form.Has("randCode") && r.Form.Has("otpCode"), "missing IAAA form fields")
			ciphertext, err := base64.StdEncoding.DecodeString(r.Form.Get("password"))
			if err != nil {
				t.Error("password is not encrypted")
			}
			plain, err := rsa.DecryptPKCS1v15(rand.Reader, key, ciphertext)
			check(t, err == nil && string(plain) == "p+a&ss", "incorrect RSA-encrypted password")
			login(w, r)
		default:
			t.Errorf("unexpected IAAA route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func iaaaFailure(w http.ResponseWriter, code, message string) {
	sendJSON(w, map[string]any{"success": false, "errors": map[string]string{"code": code, "msg": message}})
}

func TestIAAAPromptsForCaptchaAndOTP(t *testing.T) {
	var images atomic.Int32
	var submissions atomic.Int32
	image := []byte("\x89PNG\r\n\x1a\nmock")
	server := mockIAAA(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/iaaa/isMobileAuthen.do":
			sendJSON(w, map[string]any{"success": true, "isMobileAuthen": "1", "authenMode": "OTP", "isBind": true})
		case "/iaaa/servlet/DrawServlet":
			check(t, r.URL.Query().Has("Rand"), "missing CAPTCHA cache buster")
			images.Add(1)
			w.Write(image)
		default:
			return false
		}
		return true
	}, func(w http.ResponseWriter, r *http.Request) {
		check(t, r.Form.Get("otpCode") == "012345", "missing OTP code")
		if submissions.Add(1) == 1 {
			iaaaFailure(w, "E03", "需要输入图片验证码")
			return
		}
		check(t, r.Form.Get("randCode") == "AB12" && images.Load() == 1, "CAPTCHA response not submitted")
		sendJSON(w, map[string]any{"success": true, "token": "token"})
	})
	auth := authEndpoints{iaaa: server.URL}
	var prompts []ChallengeKind
	result, err := auth.authorizeIAAA(t.Context(), "user", "p+a&ss", "https://disk.example/oauth2/signin",
		func(_ context.Context, challenge LoginChallenge) (string, error) {
			prompts = append(prompts, challenge.Kind)
			if challenge.Kind == OTPCode {
				return "012345", nil
			}
			check(t, challenge.Kind == CaptchaCode && challenge.ImageSuffix == ".png" && bytes.Equal(challenge.Image, image), "incorrect CAPTCHA challenge")
			return "AB12", nil
		})
	if err != nil || result != "token" || len(prompts) != 2 || prompts[0] != OTPCode || prompts[1] != CaptchaCode {
		t.Fatalf("login = %v, prompts = %v", err, prompts)
	}
}

func TestIAAASendsOneVerificationCode(t *testing.T) {
	for _, email := range []bool{false, true} {
		name := "SMS"
		kind := SMSCode
		if email {
			name = "email"
			kind = EmailCode
		}
		t.Run(name, func(t *testing.T) {
			var sends atomic.Int32
			server := mockIAAA(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/iaaa/isMobileAuthen.do":
					sendJSON(w, map[string]any{"success": true, "isMobileAuthen": true, "authenMode": "SMS", "emailSuitable": email})
				case "/iaaa/sendSMSCode.do":
					sends.Add(1)
					check(t, r.Method == http.MethodGet && r.URL.Query().Get("userName") == "user" &&
						r.URL.Query().Get("appId") == "anyshare", "incorrect one-time code sending request")
					sendJSON(w, map[string]any{"success": true, "mobileMask": "***"})
				default:
					return false
				}
				return true
			}, func(w http.ResponseWriter, r *http.Request) {
				if r.Form.Get("smsCode") != "222222" {
					iaaaFailure(w, "E04", "验证码错误")
					return
				}
				sendJSON(w, map[string]any{"success": true, "token": "token"})
			})
			auth := authEndpoints{iaaa: server.URL}
			callback := "https://disk.example/oauth2/signin"
			_, err := auth.authorizeIAAA(t.Context(), "user", "p+a&ss", callback, nil)
			if err == nil || !strings.Contains(err.Error(), string(kind)) || sends.Load() != 0 {
				t.Fatalf("noninteractive login: %v, sends=%d", err, sends.Load())
			}
			var prompts int
			token, err := auth.authorizeIAAA(t.Context(), "user", "p+a&ss", callback,
				func(_ context.Context, challenge LoginChallenge) (string, error) {
					prompts++
					check(t, challenge.Kind == kind, "wrong challenge kind: %s", challenge.Kind)
					if prompts == 1 {
						check(t, strings.Contains(challenge.Message, "***"), "missing masked delivery destination")
						return "111111", nil
					}
					check(t, challenge.Message == "验证码错误", "missing server error on retry")
					return "222222", nil
				})
			if err != nil || token != "token" || sends.Load() != 1 || prompts != 2 {
				t.Fatalf("interactive login: %v, sends=%d, prompts=%d", err, sends.Load(), prompts)
			}
		})
	}
}

func TestIAAAShowsRejection(t *testing.T) {
	server := mockIAAA(t, nil, func(w http.ResponseWriter, r *http.Request) {
		iaaaFailure(w, "E01", "账号或密码错误")
	})
	auth := authEndpoints{iaaa: server.URL}
	_, err := auth.authorizeIAAA(t.Context(), "user", "p+a&ss", "https://disk.example/oauth2/signin", nil)
	if err == nil || !strings.Contains(err.Error(), "E01") || !strings.Contains(err.Error(), "账号或密码错误") {
		t.Fatalf("login rejection: %v", err)
	}
}
