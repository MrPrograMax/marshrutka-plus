package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"
)

// roleOption — роль как вариант в выпадающем списке при создании учётки.
type roleOption struct {
	Value models.Role
	Label string
}

// userRow — строка списка учёток с правами актора на неё.
type userRow struct {
	U          models.User
	IsSelf     bool
	CanToggle  bool // менять активность (актор управляет ролью и это не он сам)
	CanResetPw bool // сбросить пароль (управляет ролью либо это он сам)
}

type usersData struct {
	page
	Users           []userRow
	AssignableRoles []roleOption
	Error           string
}

func (s *Server) users(w http.ResponseWriter, r *http.Request) {
	s.renderUsers(w, r, "")
}

// renderUsers собирает и рисует экран учёток с учётом прав актора.
func (s *Server) renderUsers(w http.ResponseWriter, r *http.Request, msg string) {
	actor := userFrom(r.Context())
	all, err := s.d.Users.List(r.Context())
	if err != nil {
		s.fail(w, "список учёток", err)
		return
	}
	rows := make([]userRow, 0, len(all))
	for _, u := range all {
		isSelf := u.ID == actor.ID
		manage := canManage(actor.Role, u.Role)
		rows = append(rows, userRow{
			U:          u,
			IsSelf:     isSelf,
			CanToggle:  manage && !isSelf,
			CanResetPw: manage || isSelf,
		})
	}
	var opts []roleOption
	for _, role := range assignableRoles(actor.Role) {
		opts = append(opts, roleOption{Value: role, Label: roleRu(role)})
	}
	s.render(w, "users", usersData{
		page: s.page(r, "Сотрудники", "users"), Users: rows, AssignableRoles: opts, Error: msg,
	})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	actor := userFrom(r.Context())
	role := models.Role(r.FormValue("role"))
	if !canAssign(actor.Role, role) {
		s.renderUsers(w, r, "Недостаточно прав для этой роли.")
		return
	}
	if _, err := s.d.Auth.CreateUser(r.Context(), r.FormValue("login"), r.FormValue("password"), role, r.FormValue("name")); err != nil {
		s.renderUsers(w, r, "Не удалось завести учётку: "+err.Error())
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

func (s *Server) toggleUser(w http.ResponseWriter, r *http.Request) {
	actor, target, ok := s.userTarget(w, r)
	if !ok {
		return
	}
	if target.ID == actor.ID {
		s.renderUsers(w, r, "Нельзя отключить собственную учётку.")
		return
	}
	if !canManage(actor.Role, target.Role) {
		s.forbidden(w, actor)
		return
	}
	if raw := r.FormValue("active"); raw != "true" && raw != "false" {
		s.renderUsers(w, r, "Выберите действие с доступом сотрудника заново.")
		return
	}
	version, err := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if err != nil {
		s.renderUsers(w, r, userMutationError(repositories.ErrUserConflict))
		return
	}
	if err := s.d.Users.SetActive(repositories.WithUserVersion(r.Context(), version), target.ID, r.FormValue("active") == "true"); err != nil {
		s.renderUsers(w, r, userMutationError(err))
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

func (s *Server) resetUserPassword(w http.ResponseWriter, r *http.Request) {
	actor, target, ok := s.userTarget(w, r)
	if !ok {
		return
	}
	// Сбросить пароль можно управляемой учётке либо своей собственной.
	if !canManage(actor.Role, target.Role) && target.ID != actor.ID {
		s.forbidden(w, actor)
		return
	}
	version, err := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if err != nil {
		s.renderUsers(w, r, userMutationError(repositories.ErrUserConflict))
		return
	}
	if err := s.d.Auth.SetPassword(repositories.WithUserVersion(r.Context(), version), target.ID, r.FormValue("password")); err != nil {
		s.renderUsers(w, r, userMutationError(err))
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

func userMutationError(err error) string {
	switch {
	case errors.Is(err, services.ErrPasswordTooShort), errors.Is(err, services.ErrPasswordTooLong):
		return err.Error()
	case errors.Is(err, repositories.ErrUserConflict):
		return "Учётная запись уже изменена. Проверьте актуальные данные и повторите действие."
	case errors.Is(err, repositories.ErrUserAccess):
		return "Доступ к этому действию изменился. Обновите страницу и проверьте права."
	case errors.Is(err, repositories.ErrLastSuper):
		return "Нельзя отключить последнего активного супера. Сначала создайте другую учётную запись с этой ролью."
	default:
		return "Не удалось изменить учётную запись. Проверьте данные и повторите действие."
	}
}

func (s *Server) userHistory(w http.ResponseWriter, r *http.Request) {
	actor, target, ok := s.userTarget(w, r)
	if !ok {
		return
	}
	if !canManage(actor.Role, target.Role) && actor.ID != target.ID {
		s.forbidden(w, actor)
		return
	}
	s.auditHistory("users")(w, r)
}

// userTarget разбирает id из пути и грузит целевую учётку; отдаёт актора и цель.
func (s *Server) userTarget(w http.ResponseWriter, r *http.Request) (*models.User, *models.User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil, false
	}
	target, err := s.d.Users.GetByID(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return nil, nil, false
	}
	if err != nil {
		s.fail(w, "учётка", err)
		return nil, nil, false
	}
	return userFrom(r.Context()), target, true
}
