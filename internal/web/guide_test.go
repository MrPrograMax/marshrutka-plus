package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestGuideSearch(t *testing.T) {
	topic := guideTopic{
		Title: "Исправить неявку", Lead: "Пассажир подошёл",
		Keywords: "опоздание", Steps: []string{"Откройте редактирование заявки"},
		Notes: []string{"Укажите причину"}, Terms: []guideTerm{{"Места", "Без переполнения"}},
	}
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{"НЕЯВКУ", true}, {"подошел", true}, {"  подошЁл  ", true},
		{"пассажир, редактирование", true}, {"причин", true},
		{"опоздание места переполнения", true}, {"неявку пароль", false},
		{"", false}, {"?!", false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			if got := guideMatches(topic, tc.query); got != tc.want {
				t.Fatalf("query %q: got %v, want %v", tc.query, got, tc.want)
			}
		})
	}
	if guideRank(guideTopic{Title: "Неявка"}, "неявка") <= guideRank(guideTopic{Paragraphs: []string{"Также есть неявка"}}, "неявка") {
		t.Fatal("title match must rank above an incidental body mention")
	}
}

func TestGuideHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		role       models.Role
		status     int
		want, omit string
	}{
		{"login", "/help", "", 303, "", ""},
		{"driver", "/help", models.RoleDriver, 403, "Нет доступа", ""},
		{"start", "/help", models.RoleOperator, 200, "От звонка пассажира", `topic=fleet`},
		{"blank search", "/help?q=++", models.RoleOperator, 200, "От звонка пассажира", "Результаты поиска"},
		{"topic", "/help?topic=to-airport", models.RoleOperator, 200, "Пассажиров забирают с адресов", ""},
		{"unknown", "/help?topic=unknown", models.RoleOperator, 404, "Тема недоступна", ""},
		{"restricted", "/help?topic=fleet", models.RoleOperator, 404, "Тема недоступна", `href="/fleet"`},
		{"manager", "/help?topic=fleet", models.RoleManager, 200, "Перед распределением заполните парк", ""},
		{"super", "/help?topic=users", models.RoleSuper, 200, "У каждого сотрудника должен быть свой логин", ""},
		{"search", "/help?q=" + url.QueryEscape("НЕЯВКА"), models.RoleOperator, 200, "Результаты поиска", "Подходящей инструкции пока не нашли"},
		{"empty", "/help?q=zzzzzzzz", models.RoleOperator, 200, "Подходящей инструкции пока не нашли", ""},
		{"search role", "/help?q=" + url.QueryEscape("госномер"), models.RoleOperator, 200, "найдено тем: 0", `topic=fleet`},
		{"search manager", "/help?q=" + url.QueryEscape("госномер"), models.RoleManager, 200, "Парк: машины, водители и архив", "найдено тем: 0"},
		{"escape", "/help?q=" + url.QueryEscape(`<script>alert("test")</script>`), models.RoleOperator, 200, "&lt;script&gt;", `<script>alert("test")</script>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(Deps{Users: &editUsersRepo{role: tc.role}})
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			s.Register(mux)
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.role != "" {
				token, err := s.sessions.create(1, 0)
				if err != nil {
					t.Fatal(err)
				}
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d, want %d", w.Code, tc.status)
			}
			if tc.role == "" && !strings.HasPrefix(w.Header().Get("Location"), "/login?") {
				t.Fatal("anonymous help request did not redirect to login")
			}
			if tc.status == 200 || tc.status == 404 {
				if got := w.Result().Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
					t.Fatalf("content type=%s", got)
				}
			}
			body := w.Body.String()
			if tc.want != "" && !strings.Contains(body, tc.want) || tc.omit != "" && strings.Contains(body, tc.omit) {
				t.Fatalf("response must contain %q without %q", tc.want, tc.omit)
			}
		})
	}
}
