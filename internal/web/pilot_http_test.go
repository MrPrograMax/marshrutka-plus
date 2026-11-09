package web

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"
	_ "github.com/jackc/pgx/v5/stdlib"
	"golang.org/x/crypto/bcrypt"
)

type pilotHTTP struct {
	t       *testing.T
	db      *sql.DB
	server  *httptest.Server
	clients []*http.Client
	actors  []int64
	d       Deps
	ctx     context.Context
}

type pilotResponse struct {
	code           int
	body, location string
	err            error
}

func newPilotHTTP(t *testing.T) *pilotHTTP {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL не задан — HTTP-проверки с PostgreSQL пропущены")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock(918273)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(918273)`)
		_ = conn.Close()
		_ = db.Close()
	})
	if _, err = db.ExecContext(ctx, `TRUNCATE flights,bookings,dispatches,vehicles,drivers,users,notifications RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	d := Deps{Flights: repositories.NewPostgresFlightRepository(db), Bookings: repositories.NewPostgresBookingRepository(db), Vehicles: repositories.NewPostgresVehicleRepository(db), Drivers: repositories.NewPostgresDriverRepository(db), Dispatches: repositories.NewPostgresDispatchRepository(db), Users: repositories.NewPostgresUserRepository(db), Audit: repositories.NewPostgresAuditRepository(db)}
	d.Auth, d.Booking, d.Dispatch = services.NewAuthService(d.Users), services.NewBookingService(d.Bookings), services.NewDispatchService(d.Dispatches, d.Bookings)
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	h := &pilotHTTP{t: t, db: db, d: d, ctx: ctx, server: httptest.NewServer(Protect(mux))}
	t.Cleanup(h.server.Close)
	hash, err := bcrypt.GenerateFromPassword([]byte("test-password"), bcrypt.MinCost)
	h.must(err)
	for i := 0; i < 11; i++ {
		role := models.RoleOperator
		if i == 10 {
			role = models.RoleSuper
		}
		id, err := d.Users.Create(ctx, &models.User{Login: fmt.Sprintf("pilot%d", i), Name: fmt.Sprintf("[test] Оператор %d", i), Role: role, PasswordHash: string(hash)})
		h.must(err)
		h.actors = append(h.actors, id)
		jar, err := cookiejar.New(nil)
		h.must(err)
		h.clients = append(h.clients, &http.Client{Jar: jar, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
		r := h.post(i, "/login", url.Values{"login": {fmt.Sprintf("pilot%d", i)}, "password": {"test-password"}})
		h.status(r, http.StatusSeeOther)
	}
	return h
}

func (h *pilotHTTP) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}
func (h *pilotHTTP) status(r pilotResponse, code int) {
	h.t.Helper()
	h.must(r.err)
	if r.code != code {
		h.t.Fatalf("HTTP %d, want %d: %.300s", r.code, code, r.body)
	}
}
func (h *pilotHTTP) request(i int, method, path string, v url.Values) pilotResponse {
	r, err := http.NewRequestWithContext(h.ctx, method, h.server.URL+path, strings.NewReader(v.Encode()))
	if err != nil {
		return pilotResponse{err: err}
	}
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := h.clients[i].Do(r)
	if err != nil {
		return pilotResponse{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return pilotResponse{code: res.StatusCode, body: string(data), location: res.Header.Get("Location"), err: err}
}
func (h *pilotHTTP) post(i int, path string, v url.Values) pilotResponse {
	return h.request(i, http.MethodPost, path, v)
}
func (h *pilotHTTP) get(i int, path string) pilotResponse {
	return h.request(i, http.MethodGet, path, nil)
}
func hiddenValue(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing form field %s", name)
	}
	return html.UnescapeString(m[1])
}
func (h *pilotHTTP) command(i int, page, action string) string {
	h.t.Helper()
	r := h.get(i, page)
	h.status(r, 200)
	forms := regexp.MustCompile(`(?s)<form\b[^>]*>.*?</form>`).FindAllString(r.body, -1)
	for _, form := range forms {
		if strings.Contains(form, `action="`+action+`"`) {
			return hiddenValue(h.t, form, "command_key")
		}
	}
	h.t.Fatalf("form %s not found", action)
	return ""
}
func pilotParallel(n int, f func(int) pilotResponse) []pilotResponse {
	start := make(chan struct{})
	out := make([]pilotResponse, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; out[i] = f(i) }(i)
	}
	close(start)
	wg.Wait()
	return out
}
func intakeValues(key, direction string, i int) url.Values {
	return url.Values{"request_key": {key}, "direction": {direction}, "airline": {"Y7"}, "number": {"103"}, "flight_date": {"2026-11-20"}, "scheduled": {"15:30"}, "seats": {"1"}, "region": {"center"}, "customer_name": {fmt.Sprintf("[test] Пассажир %d", i)}, "phone": {fmt.Sprintf("+7900000%04d", i)}, "dropoff": {"[test] Ленинский 1"}}
}
func (h *pilotHTTP) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	h.must(h.db.QueryRowContext(h.ctx, query, args...).Scan(&n))
	return n
}
func (h *pilotHTTP) booking(id int64) *models.Booking {
	h.t.Helper()
	b, err := h.d.Bookings.Get(h.ctx, id)
	h.must(err)
	return b
}
func (h *pilotHTTP) version(i int, id int64) string {
	r := h.get(i, fmt.Sprintf("/bookings/%d/edit", id))
	h.status(r, 200)
	return hiddenValue(h.t, r.body, "version")
}

func TestPilotHTTPTenOperators(t *testing.T) {
	for _, direction := range []string{"arrival", "departure"} {
		t.Run(direction, func(t *testing.T) {
			h := newPilotHTTP(t)
			forms := make([]url.Values, 10)
			for i := range forms {
				r := h.get(i, "/bookings/new?direction="+direction)
				h.status(r, 200)
				forms[i] = intakeValues(hiddenValue(t, r.body, "request_key"), direction, i)
			}
			responses := pilotParallel(10, func(i int) pilotResponse { return h.post(i, "/bookings", forms[i]) })
			for _, r := range responses {
				h.status(r, 303)
			}
			if n := h.count(`SELECT count(*) FROM bookings`); n != 10 {
				t.Fatalf("bookings=%d", n)
			}
			if n := h.count(`SELECT count(*) FROM audit_events WHERE entity_type='bookings' AND operation='INSERT' AND actor_id IS NOT NULL`); n != 10 {
				t.Fatalf("intake audit=%d", n)
			}
			// Each actor retries an already committed request, as after a lost HTTP response.
			for i, r := range pilotParallel(10, func(i int) pilotResponse { return h.post(i, "/bookings", forms[i]) }) {
				h.status(r, 303)
				if r.location != responses[i].location {
					t.Fatal("replay changed destination")
				}
			}
			path := responses[0].location
			flight, err := strconv.ParseInt(strings.TrimPrefix(path, "/flights/"), 10, 64)
			h.must(err)
			driver, err := h.d.Drivers.Create(h.ctx, &models.Driver{Name: "[test] Driver", Phone: "123"})
			h.must(err)
			vehicle, err := h.d.Vehicles.Create(h.ctx, &models.Vehicle{Plate: "[test] А123АА24", Capacity: 8, DefaultDriverID: &driver})
			h.must(err)
			manual := url.Values{"command_key": {h.command(0, path, path+"/dispatches")}, "vehicle_id": {strconv.FormatInt(vehicle, 10)}, "driver_id": {strconv.FormatInt(driver, 10)}}
			for _, r := range pilotParallel(10, func(int) pilotResponse { return h.post(0, path+"/dispatches", manual) }) {
				h.status(r, 303)
			}
			trips, err := h.d.Dispatches.ListByFlight(h.ctx, flight)
			h.must(err)
			if len(trips) != 1 {
				t.Fatalf("manual dispatches=%d", len(trips))
			}
			trip := trips[0]
			bookings, err := h.d.Bookings.ListByFlight(h.ctx, flight)
			h.must(err)
			assign := make([]url.Values, 10)
			for i, b := range bookings {
				assign[i] = url.Values{"dispatch_id": {strconv.FormatInt(trip.ID, 10)}, "version": {h.version(i, b.ID)}}
			}
			assigned := pilotParallel(10, func(i int) pilotResponse {
				return h.post(i, fmt.Sprintf("/bookings/%d/dispatch", bookings[i].ID), assign[i])
			})
			successes := 0
			for _, r := range assigned {
				h.must(r.err)
				if r.code == 303 {
					successes++
				} else {
					h.status(r, 200)
					if !strings.Contains(r.body, "недостаточно свободных мест") {
						t.Fatal("unexpected capacity conflict")
					}
				}
			}
			if successes != 8 || h.count(`SELECT coalesce(sum(seats),0) FROM bookings WHERE dispatch_id=$1`, trip.ID) != 8 {
				t.Fatalf("accepted=%d; capacity invariant failed", successes)
			}
			// Cancel while another operator tries an old assignment. Active bookings must leave the cancelled trip.
			tripNow, err := h.d.Dispatches.Get(h.ctx, trip.ID)
			h.must(err)
			cancel := url.Values{"status": {"cancelled"}, "version": {tripNow.UpdatedAt.Format(time.RFC3339Nano)}}
			h.status(h.post(0, fmt.Sprintf("/dispatches/%d/status", trip.ID), cancel), 303)
			for i, r := range pilotParallel(10, func(i int) pilotResponse {
				return h.post(i, fmt.Sprintf("/bookings/%d/dispatch", bookings[i].ID), assign[i])
			}) {
				h.status(r, 200)
				if h.booking(bookings[i].ID).DispatchID != nil {
					t.Fatal("stale assignment restored cancelled trip")
				}
			}
			if n := h.count(`SELECT count(*) FROM bookings WHERE dispatch_id=$1`, trip.ID); n != 0 {
				t.Fatalf("stranded bookings=%d", n)
			}
			// Delayed replay of manual creation after cancellation must return its old result.
			h.status(h.post(0, path+"/dispatches", manual), 303)
			if n := h.count(`SELECT count(*) FROM dispatches`); n != 1 {
				t.Fatal("replayed creation opened a new trip")
			}
			allocations := make([]url.Values, 10)
			for i := range allocations {
				allocations[i] = url.Values{"command_key": {h.command(i, path, path+"/allocate")}}
			}
			for _, r := range pilotParallel(10, func(i int) pilotResponse { return h.post(i, path+"/allocate", allocations[i]) }) {
				h.status(r, 200)
				if strings.Contains(r.body, `role="alert"`) {
					t.Fatal("allocation failed")
				}
			}
			if n := h.count(`SELECT count(*) FROM dispatches WHERE status='planned'`); n != 1 {
				t.Fatalf("auto open trips=%d", n)
			}
			if n := h.count(`SELECT count(*) FROM bookings WHERE dispatch_id IS NOT NULL`); n != 8 {
				t.Fatalf("allocated=%d", n)
			}
			var selected int64
			h.must(h.db.QueryRow(`SELECT id FROM bookings WHERE dispatch_id IS NOT NULL ORDER BY id LIMIT 1`).Scan(&selected))
			b := h.booking(selected)
			h.status(h.post(1, fmt.Sprintf("/bookings/%d/dispatch", b.ID), url.Values{"dispatch_id": {""}, "version": {h.version(1, b.ID)}}), 303)
			// Even after later edits, replaying all ten original allocation requests changes nothing.
			for _, r := range pilotParallel(10, func(i int) pilotResponse { return h.post(i, path+"/allocate", allocations[i]) }) {
				h.status(r, 200)
			}
			if h.booking(b.ID).DispatchID != nil {
				t.Fatal("allocation replay undid another operator's removal")
			}
			// Competing status actions, then a late repeat after correction (including status ABA).
			statusPath := fmt.Sprintf("/bookings/%d/status", b.ID)
			h.status(h.post(0, statusPath, url.Values{"status": {"confirmed"}, "version": {h.version(0, b.ID)}}), 303)
			version := h.version(0, b.ID)
			results := pilotParallel(10, func(i int) pilotResponse {
				status := "no_show"
				if i%2 == 0 {
					status = "completed"
				}
				return h.post(i, statusPath, url.Values{"status": {status}, "version": {version}})
			})
			changed := 0
			for _, r := range results {
				h.must(r.err)
				if r.code == 303 {
					changed++
				} else {
					h.status(r, 200)
				}
			}
			if changed != 1 {
				t.Fatalf("status winners=%d", changed)
			}
			b = h.booking(b.ID)
			edit := url.Values{"version": {h.version(2, b.ID)}, "customer_name": {b.CustomerName}, "phone": {b.Phone}, "dropoff": {b.DropoffAddr}, "seats": {"1"}, "region": {string(b.Region)}, "status": {"confirmed"}, "reason": {"[test] Пассажир подошёл"}}
			h.status(h.post(2, fmt.Sprintf("/bookings/%d/edit", b.ID), edit), 303)
			h.status(h.post(0, statusPath, url.Values{"status": {"no_show"}, "version": {version}}), 200)
			if h.booking(b.ID).Status != models.StatusConfirmed {
				t.Fatal("stale status overwrote correction")
			}
			history := h.get(0, path+"/history")
			h.status(history, 200)
			if !strings.Contains(history.body, "[test] Оператор") {
				t.Fatal("missing audit actor")
			}
			for i := 0; i < 10; i++ {
				h.status(h.get(i, "/users"), http.StatusForbidden)
				h.status(h.post(i, "/drivers", url.Values{"command_key": {rand.Text()}, "name": {"forbidden"}, "phone": {"123"}}), http.StatusForbidden)
			}
		})
	}
}

func TestPilotHTTPDuplicateWarning(t *testing.T) {
	h := newPilotHTTP(t)
	forms := make([]url.Values, 10)
	for i := range forms {
		r := h.get(i, "/bookings/new")
		h.status(r, 200)
		forms[i] = intakeValues(hiddenValue(t, r.body, "request_key"), "arrival", 0)
	}
	results := pilotParallel(10, func(i int) pilotResponse { return h.post(i, "/bookings", forms[i]) })
	winner := -1
	warnings := 0
	for i, r := range results {
		h.must(r.err)
		if r.code == 303 {
			winner = i
		} else {
			h.status(r, 200)
			if !strings.Contains(r.body, "Возможно, заявка уже принята") {
				t.Fatal("missing duplicate warning")
			}
			warnings++
		}
	}
	if winner < 0 || warnings != 9 || h.count(`SELECT count(*) FROM bookings`) != 1 {
		t.Fatal("concurrent duplicate intake bypassed warning")
	}
	first, second := (winner+1)%10, (winner+2)%10
	forms[first].Set("duplicate_ack", hiddenValue(t, results[first].body, "duplicate_ack"))
	h.status(h.post(first, "/bookings", forms[first]), 303)
	forms[second].Set("duplicate_ack", hiddenValue(t, results[second].body, "duplicate_ack"))
	recheck := h.post(second, "/bookings", forms[second])
	h.status(recheck, 200)
	if !strings.Contains(recheck.body, "Возможно, заявка уже принята") || h.count(`SELECT count(*) FROM bookings`) != 2 {
		t.Fatal("stale duplicate confirmation accepted")
	}
	forms[second].Set("duplicate_ack", hiddenValue(t, recheck.body, "duplicate_ack"))
	h.status(h.post(second, "/bookings", forms[second]), 303)
	for _, r := range pilotParallel(10, func(int) pilotResponse { return h.post(second, "/bookings", forms[second]) }) {
		h.status(r, 303)
	}
	if h.count(`SELECT count(*) FROM bookings`) != 3 {
		t.Fatal("confirmation replay created duplicates")
	}
}

func TestPilotHTTPFleetCommandReplay(t *testing.T) {
	h := newPilotHTTP(t)
	key := h.command(10, "/fleet?view=drivers", "/drivers")
	form := url.Values{"command_key": {key}, "name": {"[test] Новый водитель"}, "phone": {"+79001234567"}}
	for _, r := range pilotParallel(10, func(int) pilotResponse { return h.post(10, "/drivers", form) }) {
		h.status(r, 303)
	}
	if h.count(`SELECT count(*) FROM drivers`) != 1 {
		t.Fatal("duplicate driver")
	}
	form.Set("phone", "+79007654321")
	r := h.post(10, "/drivers", form)
	h.status(r, 200)
	if !strings.Contains(r.body, commandReusedMessage) {
		t.Fatal("changed command accepted")
	}
	h.status(h.post(10, "/drivers", url.Values{"name": {"no key"}, "phone": {"123"}}), 409)
	if h.count(`SELECT count(*) FROM drivers`) != 1 {
		t.Fatal("missing token created a driver")
	}
}

func TestPilotHTTPPasswordResetRevokesSessions(t *testing.T) {
	h := newPilotHTTP(t)
	u, err := h.d.Users.GetByID(h.ctx, h.actors[0])
	h.must(err)
	h.status(h.post(10, fmt.Sprintf("/users/%d/password", u.ID), url.Values{"password": {"new-test-password"}, "version": {u.UpdatedAt.Format(time.RFC3339Nano)}}), 303)
	r := h.get(0, "/")
	h.status(r, 303)
	if !strings.HasPrefix(r.location, "/login") {
		t.Fatal("old session survived password reset")
	}
	if h.count(`SELECT count(*) FROM audit_events WHERE entity_type='users' AND entity_id=$1 AND operation='PASSWORD_RESET' AND actor_id=$2`, u.ID, h.actors[10]) != 1 {
		t.Fatal("password reset missing from audit")
	}
	if h.count(`SELECT count(*) FROM audit_events WHERE entity_type='users' AND (before_data ? 'password_hash' OR after_data ? 'password_hash')`) != 0 {
		t.Fatal("password hash leaked into audit")
	}
	history := h.get(10, fmt.Sprintf("/users/%d/history", u.ID))
	h.status(history, 200)
	if !strings.Contains(history.body, "сменён пароль; прежние сессии отозваны") {
		t.Fatal("missing reset in user history")
	}
	// Login with the new password, then disable and re-enable: the old cookie cannot revive.
	h.status(h.post(0, "/login", url.Values{"login": {u.Login}, "password": {"new-test-password"}}), 303)
	for _, active := range []string{"false", "true"} {
		u, err = h.d.Users.GetByID(h.ctx, u.ID)
		h.must(err)
		h.status(h.post(10, fmt.Sprintf("/users/%d/active", u.ID), url.Values{"active": {active}, "version": {u.UpdatedAt.Format(time.RFC3339Nano)}}), 303)
	}
	h.status(h.get(0, "/"), 303)
}

func TestPilotHTTPConcurrentPasswordEdits(t *testing.T) {
	h := newPilotHTTP(t)
	u, err := h.d.Users.GetByID(h.ctx, h.actors[0])
	h.must(err)
	path := fmt.Sprintf("/users/%d/password", u.ID)
	results := pilotParallel(10, func(i int) pilotResponse {
		return h.post(10, path, url.Values{"password": {fmt.Sprintf("[test] password %d", i)}, "version": {u.UpdatedAt.Format(time.RFC3339Nano)}})
	})
	success := 0
	for _, r := range results {
		h.must(r.err)
		if r.code == 303 {
			success++
		} else {
			h.status(r, 200)
			if !strings.Contains(r.body, userMutationError(repositories.ErrUserConflict)) {
				t.Fatal("lost password conflict")
			}
		}
	}
	if success != 1 {
		t.Fatalf("password changes=%d", success)
	}
	if h.count(`SELECT count(*) FROM audit_events WHERE entity_type='users' AND operation='PASSWORD_RESET'`) != 1 {
		t.Fatal("duplicate password change")
	}
	// A delayed old access form cannot reactivate or disable the modified account.
	h.status(h.post(10, fmt.Sprintf("/users/%d/active", u.ID), url.Values{"active": {"false"}, "version": {u.UpdatedAt.Format(time.RFC3339Nano)}}), 200)
	u, err = h.d.Users.GetByID(h.ctx, u.ID)
	h.must(err)
	if !u.Active {
		t.Fatal("stale access form changed account")
	}
}

func TestPilotHTTPCrossOriginProtection(t *testing.T) {
	h := newPilotHTTP(t)
	for _, path := range []string{"/login", "/bookings", "/drivers"} {
		r, err := http.NewRequest(http.MethodPost, h.server.URL+path, strings.NewReader("name=test"))
		h.must(err)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://another-site.invalid")
		res, err := h.clients[10].Do(r)
		h.must(err)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-site %s: %d", path, res.StatusCode)
		}
	}
	if h.count(`SELECT count(*) FROM bookings`) != 0 || h.count(`SELECT count(*) FROM drivers`) != 0 {
		t.Fatal("cross-site mutation committed")
	}
	r, err := http.NewRequest(http.MethodPost, h.server.URL+"/bookings", strings.NewReader("padding="+strings.Repeat("x", 1<<20)))
	h.must(err)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := h.clients[0].Do(r)
	h.must(err)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest && res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize form=%d", res.StatusCode)
	}
}
