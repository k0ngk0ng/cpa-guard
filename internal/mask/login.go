package mask

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"
)

const sessionLifetime = 12 * time.Hour
const sessionCookie = "cpa_guard_session"

type dashboardSessions struct {
	mu      sync.Mutex
	expires map[[32]byte]time.Time
}

func (s *dashboardSessions) start() string {
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var oldest [32]byte
	var earliest time.Time
	for id, expires := range s.expires {
		if !expires.After(now) {
			delete(s.expires, id)
		} else if earliest.IsZero() || expires.Before(earliest) {
			oldest, earliest = id, expires
		}
	}
	if len(s.expires) >= 64 {
		delete(s.expires, oldest)
	}
	s.expires[sha256.Sum256([]byte(token))] = now.Add(sessionLifetime)
	return token
}

func (s *dashboardSessions) check(r *http.Request, revoke bool) bool {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	id := sha256.Sum256([]byte(cookie.Value))
	s.mu.Lock()
	defer s.mu.Unlock()
	valid := s.expires[id].After(time.Now())
	if revoke || !valid {
		delete(s.expires, id)
	}
	return valid
}

func setSession(w http.ResponseWriter, r *http.Request, token string) {
	age := int(sessionLifetime.Seconds())
	if token == "" {
		age = -1
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/guard/", MaxAge: age, HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/guard/", http.StatusSeeOther)
}

var dashboardOrigin = http.NewCrossOriginProtection()

func (g *processor) authenticateDashboard(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !g.adminEnabled {
		http.NotFound(w, r)
		return false
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; img-src data:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	if dashboardOrigin.Check(r) != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	if r.URL.Path == "/guard/login" || r.URL.Path == "/guard/logout" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return false
		}
		if r.URL.Path == "/guard/logout" {
			g.sessions.check(r, true)
			setSession(w, r, "")
			return false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if r.ParseForm() != nil || len(r.PostForm["password"]) != 1 {
			http.Error(w, "invalid login request", http.StatusBadRequest)
			return false
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("password")))
		if subtle.ConstantTimeCompare(sum[:], g.adminHash[:]) != 1 {
			showLogin(w, http.StatusUnauthorized)
			return false
		}
		g.sessions.check(r, true)
		setSession(w, r, g.sessions.start())
		return false
	}
	if g.sessions.check(r, false) {
		return true
	}
	if r.Method == http.MethodGet && r.URL.Path == "/guard/" {
		showLogin(w, http.StatusOK)
	} else {
		http.Error(w, "authentication required", http.StatusUnauthorized)
	}
	return false
}

func showLogin(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	loginPage.Execute(w, status == http.StatusUnauthorized)
}

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="zh-CN"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="data:,"><title>登录 · Guard</title>
<style>
:root{color-scheme:light dark;font:15px/1.5 system-ui,sans-serif;--paper:#f4f8f6;--card:white;--ink:#172d29;--line:#d2e0d9;--accent:#14634f;--button:white;--error:#b42318}
@media(prefers-color-scheme:dark){:root{--paper:#111d18;--card:#182921;--ink:#e2ede7;--line:#405d50;--accent:#9cdbc6;--button:#10241d;--error:#ffafa3}}
*{box-sizing:border-box}
body{margin:0;background:var(--paper);color:var(--ink);display:grid;place-items:center;min-height:100svh;padding:16px}
main{width:min(100%,380px);padding:32px;background:var(--card);border:1px solid var(--line);border-radius:14px;box-shadow:0 14px 40px #10241d0a}
h1{display:flex;align-items:center;gap:10px;margin:0 0 26px;font-size:1.5rem}
svg{width:28px;color:var(--accent)}
label{font-size:.92rem;font-weight:550}
input,button{display:block;width:100%;font:inherit;border-radius:7px;padding:10px 12px}
input{margin-top:7px;background:var(--paper);color:inherit;border:1px solid var(--line)}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
button{margin-top:22px;background:var(--accent);color:var(--button);font-weight:600;border:0;cursor:pointer}
p{margin:10px 0 0;color:var(--error);font-size:.9rem}
</style></head>
<body><main><h1><svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"><path d="M12 2 3 5v6c0 5 4 9 9 11 5-2 9-6 9-11V5Z"/><path d="m8 12 3 3 5-6"/></svg>Guard</h1>
<form method="post" action="/guard/login">
<label for="password">管理员密码</label>
<input id="password" type="password" name="password" autocomplete="current-password" required autofocus{{if .}} aria-invalid="true" aria-describedby="error"{{end}}>
{{if .}}<p role="alert" id="error">密码错误，请重试</p>{{end}}
<button type="submit">登录</button>
</form></main></body></html>`))
