package web

import (
	"context"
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

type editDriverRepo struct {
	repositories.DriverRepository
	saved *models.Driver
}

func (f *editDriverRepo) Get(_ context.Context, id int64) (*models.Driver, error) {
	if id != 1 {
		return nil, repositories.ErrNotFound
	}
	return &models.Driver{ID: 1, Name: "[test] Driver", Phone: "+70000000001"}, nil
}
func (f *editDriverRepo) Update(_ context.Context, d *models.Driver) error { f.saved = d; return nil }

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
	token, err := server.sessions.create(1)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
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
			values := url.Values{"name": {" [test] Updated "}, "phone": {" +70000000002 "}, "plate": {" NEW-PLATE "}, "capacity": {"12"}, "q": {"test"}, "archive": {"1"}}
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
	w = editRequest(t, models.RoleSuper, "POST", "/vehicles/1/edit", url.Values{"plate": {"DUPLICATE"}, "capacity": {"8"}}, v, d)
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
