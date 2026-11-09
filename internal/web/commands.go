package web

import (
	"net/http"
	"strings"

	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

const commandReusedMessage = "Эта форма уже отправлена с другими данными. Проверьте результат и откройте новую форму для следующего действия."

func validRequestKey(key string) bool {
	return len(key) >= 26 && len(key) <= 128 && strings.Trim(key, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

// command применяется после guard: автор команды всегда взят из активной сессии.
func (s *Server) command(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Некорректная форма", http.StatusBadRequest)
			return
		}
		key := r.PostForm.Get("command_key")
		if !validRequestKey(key) {
			w.WriteHeader(http.StatusConflict)
			s.render(w, "command-expired", s.page(r, "Обновите страницу", ""))
			return
		}
		next(w, r.WithContext(repositories.WithCommand(r.Context(), key)))
	}
}
