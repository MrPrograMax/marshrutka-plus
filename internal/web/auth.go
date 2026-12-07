package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// sessionCookie — имя куки с идентификатором сессии.
const sessionCookie = "mp_session"

// ctxKey — приватный тип ключа контекста, чтобы не пересекаться с чужими.
type ctxKey int

const userCtxKey ctxKey = 0

// userFrom достаёт вошедшего пользователя из контекста запроса (или nil).
func userFrom(ctx context.Context) *models.User {
	u, _ := ctx.Value(userCtxKey).(*models.User)
	return u
}

// sessEntry — запись сессии: чей это вход и когда истекает.
type sessEntry struct {
	userID          int64
	securityVersion int64
	expires         time.Time
}

// sessionStore — серверное хранилище сессий в памяти. Один VPS, единицы
// пользователей: перезапуск разлогинивает всех — приемлемо для MVP-0
// (решение №21: сессии, не персистентный стор). Потокобезопасно.
type sessionStore struct {
	mu  sync.Mutex
	m   map[string]sessEntry
	ttl time.Duration
}

func newSessionStore(ttl time.Duration) *sessionStore {
	return &sessionStore{m: make(map[string]sessEntry), ttl: ttl}
}

// create заводит сессию для пользователя и возвращает её идентификатор.
func (s *sessionStore) create(userID, securityVersion int64) (string, error) {
	id, err := newSessionID()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	for key, entry := range s.m {
		if time.Now().After(entry.expires) {
			delete(s.m, key)
		}
	}
	s.m[id] = sessEntry{userID: userID, securityVersion: securityVersion, expires: time.Now().Add(s.ttl)}
	s.mu.Unlock()
	return id, nil
}

// get возвращает сессию; истёкшую удаляет.
func (s *sessionStore) get(id string) (sessEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok {
		return sessEntry{}, false
	}
	if time.Now().After(e.expires) {
		delete(s.m, id)
		return sessEntry{}, false
	}
	return e, true
}

// destroy удаляет сессию (выход).
func (s *sessionStore) destroy(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

func newSessionID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// currentUser восстанавливает вошедшего пользователя по куке сессии.
// Пользователь загружается из БД на каждый запрос: отключение учётки
// (active=false) начинает действовать сразу. Любая осечка → nil.
func (s *Server) currentUser(r *http.Request) *models.User {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	session, ok := s.sessions.get(c.Value)
	if !ok {
		return nil
	}
	u, err := s.d.Users.GetByID(r.Context(), session.userID)
	if err != nil || !u.Active || u.SecurityVersion != session.securityVersion {
		s.sessions.destroy(c.Value)
		return nil
	}
	return u
}

func (s *Server) setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.sessions.ttl.Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// guard оборачивает обработчик проверкой входа и роли. Не вошедших ведёт на
// /login (htmx — через HX-Redirect), при нехватке прав — на страницу «нет доступа».
func (s *Server) guard(roles []models.Role, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.currentUser(r)
		if u == nil {
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusOK)
				return
			}
			target := "/"
			if r.Method == http.MethodGet {
				target = r.URL.RequestURI()
			}
			http.Redirect(w, r, "/login?next="+url.QueryEscape(target), http.StatusSeeOther)
			return
		}
		if !hasRole(u.Role, roles) {
			s.forbidden(w, u)
			return
		}
		ctx := context.WithValue(r.Context(), userCtxKey, u)
		next(w, r.WithContext(repositories.WithActor(ctx, u.ID)))
	}
}

func hasRole(role models.Role, allowed []models.Role) bool {
	for _, a := range allowed {
		if role == a {
			return true
		}
	}
	return false
}

// canManage сообщает, вправе ли актор заводить учётку с ролью target и управлять
// ею (решение №18): супер — любые роли, менеджер — только оператор и водитель.
func canManage(actor, target models.Role) bool {
	switch actor {
	case models.RoleSuper:
		return true
	case models.RoleManager:
		return target == models.RoleOperator || target == models.RoleDriver
	default:
		return false
	}
}

// assignableRoles — роли, которые актор вправе назначать при создании учётки.
func assignableRoles(actor models.Role) []models.Role {
	switch actor {
	case models.RoleSuper:
		return []models.Role{models.RoleSuper, models.RoleManager, models.RoleOperator, models.RoleDriver}
	case models.RoleManager:
		return []models.Role{models.RoleOperator, models.RoleDriver}
	}
	return nil
}

// canAssign проверяет, что target — из числа ролей, назначаемых актором.
// Строже canManage: отсекает и неизвестные строки роли из формы.
func canAssign(actor, target models.Role) bool {
	for _, r := range assignableRoles(actor) {
		if r == target {
			return true
		}
	}
	return false
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	// Уже вошедшего сразу на доску.
	if s.currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, "login", loginData{Next: safeNext(r.URL.Query().Get("next"))})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	login := r.FormValue("login")
	next := safeNext(r.FormValue("next"))
	u, err := s.d.Auth.Authenticate(r.Context(), login, r.FormValue("password"))
	if err != nil {
		s.render(w, "login", loginData{Next: next, Login: login, Error: "Неверный логин или пароль."})
		return
	}
	id, err := s.sessions.create(u.ID, u.SecurityVersion)
	if err != nil {
		s.fail(w, "создание сессии", err)
		return
	}
	s.setSessionCookie(w, id)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.destroy(c.Value)
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// forbidden рисует страницу «нет доступа» для вошедшего, но не той роли.
func (s *Server) forbidden(w http.ResponseWriter, u *models.User) {
	w.WriteHeader(http.StatusForbidden)
	s.render(w, "forbidden", forbiddenData{page: pageForUser(u, "Нет доступа", "")})
}

// safeNext допускает только локальные пути (начинаются с одного «/»),
// чтобы open-redirect не увёл на чужой домен после входа.
func safeNext(next string) string {
	if len(next) < 1 || next[0] != '/' || (len(next) > 1 && next[1] == '/') {
		return "/"
	}
	return next
}
