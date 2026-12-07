package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

type editVehicleRepo struct {
	repositories.VehicleRepository
	saved   *models.Vehicle
	saveErr error
}

func (f *editVehicleRepo) Get(_ context.Context, id int64) (*models.Vehicle, error) {
	if id != 1 {
		return nil, repositories.ErrNotFound
	}
	return &models.Vehicle{ID: 1, Plate: "[test] А001АА", Name: "Van", Capacity: 8}, nil
}
func (f *editVehicleRepo) Update(_ context.Context, v *models.Vehicle) error {
	f.saved = v
	return f.saveErr
}

func (f *editVehicleRepo) Create(_ context.Context, v *models.Vehicle) (int64, error) {
	f.saved = v
	return 1, f.saveErr
}

func (f *editVehicleRepo) List(context.Context) ([]models.Vehicle, error) { return nil, nil }

type editDriverRepo struct {
	repositories.DriverRepository
	saved   *models.Driver
	saveErr error
}

func (f *editDriverRepo) Get(_ context.Context, id int64) (*models.Driver, error) {
	if id != 1 {
		return nil, repositories.ErrNotFound
	}
	return &models.Driver{ID: 1, Name: "[test] Driver", Phone: "+70000000001"}, nil
}
func (f *editDriverRepo) Update(_ context.Context, d *models.Driver) error { f.saved = d; return nil }

func (f *editDriverRepo) Create(_ context.Context, d *models.Driver) (int64, error) {
	f.saved = d
	return 1, f.saveErr
}

func (f *editDriverRepo) List(context.Context) ([]models.Driver, error) {
	return []models.Driver{{ID: 1, Name: "[test] Driver", Active: true}}, nil
}

type editUsersRepo struct {
	repositories.UserRepository
	role models.Role
}

func (f *editUsersRepo) GetByID(_ context.Context, id int64) (*models.User, error) {
	return &models.User{ID: id, Role: f.role, Active: true}, nil
}

func editRequest(t *testing.T, role models.Role, method, path string, values url.Values, vehicles *editVehicleRepo, drivers *editDriverRepo) *httptest.ResponseRecorder {
	t.Helper()
	server, err := New(Deps{Vehicles: vehicles, Drivers: drivers, Users: &editUsersRepo{role: role}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := server.sessions.create(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	if method == http.MethodPost && (path == "/vehicles" || path == "/drivers") {
		values.Set("command_key", "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	}
	req := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestFleetEditingPermissions(t *testing.T) {
	for _, role := range []models.Role{models.RoleOperator, models.RoleDriver} {
		for _, method := range []string{"GET", "POST"} {
			for _, path := range []string{"/vehicles/1/edit", "/drivers/1/edit"} {
				v, d := &editVehicleRepo{}, &editDriverRepo{}
				w := editRequest(t, role, method, path, nil, v, d)
				if w.Code != http.StatusForbidden || v.saved != nil || d.saved != nil {
					t.Fatalf("%s %s: unauthorized edit for %s", method, path, role)
				}
			}
		}
	}
}

func TestFleetEditFormsAndSave(t *testing.T) {
	for _, role := range []models.Role{models.RoleManager, models.RoleSuper} {
		for _, view := range []string{"vehicles", "drivers"} {
			v, d := &editVehicleRepo{}, &editDriverRepo{}
			path := "/" + view + "/1/edit"
			w := editRequest(t, role, "GET", path+"?archive=1&q=test", nil, v, d)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "Сохранить изменения") || !strings.Contains(w.Body.String(), "В архиве") {
				t.Fatalf("edit form failed: %d", w.Code)
			}
			values := url.Values{"version": {"0001-01-01T00:00:00Z"}, "name": {" [test] Updated "}, "phone": {" +70000000002 "}, "plate": {" NEW-PLATE "}, "capacity": {"12"}, "q": {"test"}, "archive": {"1"}}
			w = editRequest(t, role, "POST", path, values, v, d)
			if w.Code != 303 || w.Header().Get("Location") != fleetURL(view, "test", true) {
				t.Fatalf("edit failed or lost archive: %d", w.Code)
			}
			if view == "vehicles" && (v.saved == nil || v.saved.ID != 1 || v.saved.Plate != "NEW-PLATE" || v.saved.Capacity != 12) {
				t.Fatal("vehicle fields not saved")
			}
			if view == "drivers" && (d.saved == nil || d.saved.ID != 1 || d.saved.Name != "[test] Updated" || d.saved.Phone != "+70000000002") {
				t.Fatal("driver fields not saved")
			}
		}
	}
}

func TestFleetEditValidationAndErrors(t *testing.T) {
	v, d := &editVehicleRepo{}, &editDriverRepo{}
	w := editRequest(t, models.RoleSuper, "POST", "/vehicles/1/edit", url.Values{"plate": {"New"}, "capacity": {"0"}}, v, d)
	if v.saved != nil || !strings.Contains(w.Body.String(), "положительное целое") {
		t.Fatal("invalid capacity persisted")
	}
	w = editRequest(t, models.RoleSuper, "POST", "/drivers/1/edit", url.Values{"name": {" "}, "phone": {"123"}}, v, d)
	if d.saved != nil || !strings.Contains(w.Body.String(), "Укажите ФИО") {
		t.Fatal("blank driver name persisted")
	}
	v.saveErr = repositories.ErrDuplicatePlate
	w = editRequest(t, models.RoleSuper, "POST", "/vehicles/1/edit", url.Values{"version": {"0001-01-01T00:00:00Z"}, "plate": {"DUPLICATE"}, "capacity": {"8"}}, v, d)
	if !strings.Contains(w.Body.String(), "уже есть в парке или архиве") || !strings.Contains(w.Body.String(), `value="DUPLICATE"`) {
		t.Fatal("duplicate error or submitted form missing")
	}
	for _, path := range []string{"/vehicles/99/edit", "/drivers/99/edit", "/drivers/no-id/edit"} {
		w = editRequest(t, models.RoleSuper, "GET", path, nil, v, d)
		if w.Code != 404 {
			t.Fatalf("missing edit %s: %d", path, w.Code)
		}
	}
}

func TestFleetCreationValidation(t *testing.T) {
	for _, tc := range []struct{ path, field, value string }{
		{"vehicles", "plate", " \t\u00a0 "}, {"vehicles", "capacity", "0"},
		{"vehicles", "capacity", "2147483648"}, {"vehicles", "capacity", "999999999999999999999"},
		{"drivers", "name", " \t "}, {"drivers", "phone", " \n "},
	} {
		t.Run(tc.path+"/"+tc.field+"/"+tc.value, func(t *testing.T) {
			v, d := &editVehicleRepo{}, &editDriverRepo{}
			values := url.Values{"plate": {"[test] М001ММ"}, "capacity": {"12"}, "name": {"[test] Имя"}, "phone": {"+70000000001"}}
			values.Set(tc.field, tc.value)
			w := editRequest(t, models.RoleSuper, "POST", "/"+tc.path, values, v, d)
			if v.saved != nil || d.saved != nil || !strings.Contains(w.Body.String(), `role="alert"`) {
				t.Fatal("invalid form persisted or missing validation error")
			}
		})
	}
	for _, path := range []string{"vehicles", "drivers"} {
		v, d := &editVehicleRepo{}, &editDriverRepo{}
		values := url.Values{"plate": {" \u00a0М001ММ\t "}, "capacity": {"12"}, "name": {" Имя "}, "phone": {" +70000000001 "}}
		w := editRequest(t, models.RoleSuper, "POST", "/"+path, values, v, d)
		if w.Code != 303 || path == "vehicles" && (v.saved.Plate != "М001ММ" || v.saved.Name != "Имя") || path == "drivers" && (d.saved.Name != "Имя" || d.saved.Phone != "+70000000001") {
			t.Fatal("valid values not trimmed or saved")
		}
	}
}

func TestFleetCreationErrorsPreserveForm(t *testing.T) {
	for _, tc := range []struct {
		path, message string
		err           error
	}{
		{"vehicles", "уже есть в парке или архиве", repositories.ErrDuplicatePlate},
		{"vehicles", "Не удалось добавить машину", errors.New("SQLSTATE 23505 secret-detail")},
		{"drivers", "Не удалось добавить водителя", errors.New("SQLSTATE secret-detail")},
	} {
		v, d := &editVehicleRepo{saveErr: tc.err}, &editDriverRepo{saveErr: tc.err}
		values := url.Values{"plate": {"[test] М001ММ"}, "capacity": {"12"}, "name": {`[test] <Имя>`}, "phone": {"+70000000001"}, "q": {"test"}}
		w := editRequest(t, models.RoleSuper, "POST", "/"+tc.path, values, v, d)
		body := w.Body.String()
		for _, want := range []string{tc.message, `value="[test] &lt;Имя&gt;"`, `value="test"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %q", want)
			}
		}
		if strings.Contains(body, "SQLSTATE") || strings.Contains(body, "secret-detail") {
			t.Fatal("database error leaked")
		}
		if tc.path == "vehicles" && (!strings.Contains(body, `value="[test] М001ММ"`) || !strings.Contains(body, `value="12"`)) {
			t.Fatal("vehicle form cleared")
		}
		if tc.path == "drivers" && !strings.Contains(html.UnescapeString(body), `value="+70000000001"`) {
			t.Fatal("driver form cleared")
		}
	}
}
