package e2e

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func guardRequest(t *testing.T, f *fixture, method, path, form string, cookie *http.Cookie, headers http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.url+"/guard/"+path, strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range headers {
		req.Header[name] = values
	}
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.Header.Get("WWW-Authenticate") != "" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("dashboard issued an HTTP challenge or allowed caching", path)
	}
	return res
}

func loginCookie(t *testing.T, f *fixture, password string, headers http.Header) *http.Cookie {
	t.Helper()
	form := url.Values{"password": {password}}.Encode()
	res := guardRequest(t, f, "POST", "login", form, nil, headers)
	defer res.Body.Close()
	if res.StatusCode != 303 || res.Header.Get("Location") != "/guard/" || len(res.Cookies()) != 1 {
		t.Fatal("dashboard login failed", res.StatusCode)
	}
	cookie := res.Cookies()[0]
	if !cookie.HttpOnly || cookie.Path != "/guard/" || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge <= 0 || len(cookie.Value) < 26 || strings.Contains(cookie.Value, password) {
		t.Fatal("invalid session cookie")
	}
	return cookie
}

func adminCookie(t *testing.T, f *fixture) *http.Cookie {
	t.Helper()
	return loginCookie(t, f, "admin-test-password", nil)
}

func TestGuardLoginSessions(t *testing.T) {
	f := start(t, func(http.ResponseWriter, *http.Request) { t.Error("dashboard reached upstream") })
	monitored(t, f)
	login := guardRequest(t, f, "GET", "", "", nil, nil)
	body, _ := io.ReadAll(login.Body)
	if login.StatusCode != 200 || strings.Contains(string(body), "guard-rows") || login.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("unauthenticated dashboard did not isolate the login page", login.StatusCode)
	}
	check(t, string(body), `action="/guard/login"`, `type="password"`, `autocomplete="current-password"`, "登录")
	invalid := guardRequest(t, f, "POST", "login", "password=invalid-client-key", nil, nil)
	body, _ = io.ReadAll(invalid.Body)
	if invalid.StatusCode != 401 || len(invalid.Cookies()) != 0 || strings.Contains(string(body), "invalid-client-key") || !strings.Contains(string(body), "密码错误") {
		t.Fatal("invalid login did not return a safe error")
	}
	cross := http.Header{"Origin": {"https://other.example"}}
	if res := guardRequest(t, f, "POST", "login", "password=admin-test-password", nil, cross); res.StatusCode != 403 {
		t.Fatal("cross-origin login allowed")
	}
	for _, path := range []string{"keys", "app.js", "data"} {
		if res := guardRequest(t, f, "GET", path, "", nil, nil); res.StatusCode != 401 {
			t.Fatal("unprotected dashboard route", path, res.StatusCode)
		}
	}
	secure := loginCookie(t, f, "admin-test-password", http.Header{"X-Forwarded-Proto": {"https"}})
	if !secure.Secure {
		t.Fatal("missing secure cookie behind HTTPS proxy")
	}
	cookie := adminCookie(t, f)
	config := settingsOf(t, f)
	config["allow_keys"] = []string{"key-one"}
	saveSettings(t, f, config)
	if res := guardRequest(t, f, "POST", "logout", "", cookie, cross); res.StatusCode != 403 {
		t.Fatal("cross-origin logout allowed")
	}
	if res := guardRequest(t, f, "GET", "keys", "", cookie, nil); res.StatusCode != 200 {
		t.Fatal("login lost before logout")
	}
	out := guardRequest(t, f, "POST", "logout", "", cookie, nil)
	if out.StatusCode != 303 || len(out.Cookies()) != 1 || out.Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout did not clear session")
	}
	if res := guardRequest(t, f, "GET", "keys", "", cookie, nil); res.StatusCode != 401 {
		t.Fatal("logged out session remained valid")
	}
	config["admin_key"] = "new-admin-password"
	delete(config, "admin_key_env")
	saveSettings(t, f, config)
	if res := guardRequest(t, f, "GET", "keys", "", secure, nil); res.StatusCode != 401 {
		t.Fatal("password change did not invalidate existing sessions")
	}
	loginCookie(t, f, "new-admin-password", nil)
}
