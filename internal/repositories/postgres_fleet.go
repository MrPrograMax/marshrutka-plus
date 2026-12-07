package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// Compile-time проверки соответствия контрактам парка.
var (
	_ VehicleRepository  = (*PostgresVehicleRepository)(nil)
	_ DriverRepository   = (*PostgresDriverRepository)(nil)
	_ DispatchRepository = (*PostgresDispatchRepository)(nil)
)

// --- машины ---

// PostgresVehicleRepository — машины парка поверх database/sql (+ squirrel).
type PostgresVehicleRepository struct {
	db *sql.DB
}

// NewPostgresVehicleRepository создаёт репозиторий машин над готовым *sql.DB.
func NewPostgresVehicleRepository(db *sql.DB) *PostgresVehicleRepository {
	return &PostgresVehicleRepository{db: db}
}

var vehicleColumns = []string{"id", "plate", "name", "capacity", "active", "created_at", "updated_at", "default_driver_id"}

// ErrDuplicatePlate означает, что госномер уже занят другой машиной, включая архив.
var ErrDuplicatePlate = errors.New("duplicate vehicle plate")

// ErrFleetConflict означает, что запись парка изменена после открытия формы.
var ErrFleetConflict = errors.New("fleet record changed since the form was opened")

// Update обновляет реквизиты, не затрагивая состояние архива и связи с подачами.
func (r *PostgresVehicleRepository) Update(ctx context.Context, v *models.Vehicle) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	capacity, err := lockVehicle(ctx, tx, v.ID)
	if err != nil {
		return err
	}
	if err := checkFleetVersion(ctx, tx, "vehicles", v.ID, v.UpdatedAt); err != nil {
		return err
	}
	if v.Capacity < capacity {
		var overflow bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM dispatches d JOIN bookings b ON b.dispatch_id=d.id
			WHERE d.vehicle_id=$1 AND d.status IN ('planned','dispatched')
			AND b.status IN ('new','confirmed','completed')
			GROUP BY d.id HAVING sum(b.seats)>$2)`, v.ID, v.Capacity).Scan(&overflow)
		if err != nil {
			return err
		}
		if overflow {
			return ErrCapacityExceeded
		}
	}
	query, args, err := builder.Update("vehicles").Set("plate", strings.TrimSpace(v.Plate)).
		Set("name", v.Name).Set("default_driver_id", v.DefaultDriverID).Set("capacity", v.Capacity).Set("updated_at", sq.Expr("greatest(clock_timestamp(),updated_at+interval '1 microsecond')")).
		Where(sq.Eq{"id": v.ID}).ToSql()
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return ErrDuplicatePlate
		}
		return fmt.Errorf("update vehicle: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// Create сохраняет машину. Поле active не вставляется — новая машина активна
// по умолчанию (DEFAULT true в схеме); вывести из парка можно через SetActive.
func (r *PostgresVehicleRepository) Create(ctx context.Context, v *models.Vehicle) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	var id int64
	receipt, replay, err := readCommand(ctx, tx, "vehicle.create", struct {
		Plate, Name string
		Capacity    int
		Driver      *int64
	}{strings.TrimSpace(v.Plate), v.Name, v.Capacity, v.DefaultDriverID}, &id)
	if err != nil || replay {
		return id, err
	}
	query, args, err := builder.Insert("vehicles").
		Columns("plate", "name", "capacity", "default_driver_id").
		Values(strings.TrimSpace(v.Plate), v.Name, v.Capacity, v.DefaultDriverID).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return 0, ErrDuplicatePlate
		}
		return 0, fmt.Errorf("create vehicle: %w", err)
	}
	return id, receipt.commit(ctx, tx, id)
}

func (r *PostgresVehicleRepository) Get(ctx context.Context, id int64) (*models.Vehicle, error) {
	query, args, err := builder.Select(vehicleColumns...).From("vehicles").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	v, err := scanVehicle(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get vehicle: %w", err)
	}
	return v, nil
}

func (r *PostgresVehicleRepository) List(ctx context.Context) ([]models.Vehicle, error) {
	query, args, err := builder.Select(vehicleColumns...).From("vehicles").OrderBy("plate").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list vehicles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Vehicle
	for rows.Next() {
		v, err := scanVehicle(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

func (r *PostgresVehicleRepository) SetActive(ctx context.Context, id int64, active bool) error {
	return setActive(ctx, r.db, "vehicles", id, active)
}

func scanVehicle(s rowScanner) (*models.Vehicle, error) {
	var v models.Vehicle
	if err := s.Scan(&v.ID, &v.Plate, &v.Name, &v.Capacity, &v.Active, &v.CreatedAt, &v.UpdatedAt, &v.DefaultDriverID); err != nil {
		return nil, err
	}
	return &v, nil
}

// --- водители ---

// PostgresDriverRepository — водители поверх database/sql (+ squirrel).
type PostgresDriverRepository struct {
	db *sql.DB
}

// NewPostgresDriverRepository создаёт репозиторий водителей над готовым *sql.DB.
func NewPostgresDriverRepository(db *sql.DB) *PostgresDriverRepository {
	return &PostgresDriverRepository{db: db}
}

var driverColumns = []string{"id", "name", "phone", "active", "created_at", "updated_at"}

// Update обновляет ФИО и телефон, не затрагивая состояние архива и связи с подачами.
func (r *PostgresDriverRepository) Update(ctx context.Context, d *models.Driver) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	if err := checkFleetVersion(ctx, tx, "drivers", d.ID, d.UpdatedAt); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE drivers SET name=$2,phone=$3,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, d.ID, d.Name, d.Phone)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Create сохраняет водителя. Поле active не вставляется — новый водитель активен
// по умолчанию (DEFAULT true в схеме).
func (r *PostgresDriverRepository) Create(ctx context.Context, d *models.Driver) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	var id int64
	receipt, replay, err := readCommand(ctx, tx, "driver.create", struct{ Name, Phone string }{d.Name, d.Phone}, &id)
	if err != nil || replay {
		return id, err
	}
	query, args, err := builder.Insert("drivers").
		Columns("name", "phone").
		Values(d.Name, d.Phone).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create driver: %w", err)
	}
	return id, receipt.commit(ctx, tx, id)
}

func (r *PostgresDriverRepository) Get(ctx context.Context, id int64) (*models.Driver, error) {
	query, args, err := builder.Select(driverColumns...).From("drivers").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	d, err := scanDriver(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get driver: %w", err)
	}
	return d, nil
}

func (r *PostgresDriverRepository) List(ctx context.Context) ([]models.Driver, error) {
	query, args, err := builder.Select(driverColumns...).From("drivers").OrderBy("name").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list drivers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Driver
	for rows.Next() {
		d, err := scanDriver(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (r *PostgresDriverRepository) SetActive(ctx context.Context, id int64, active bool) error {
	return setActive(ctx, r.db, "drivers", id, active)
}

func scanDriver(s rowScanner) (*models.Driver, error) {
	var d models.Driver
	if err := s.Scan(&d.ID, &d.Name, &d.Phone, &d.Active, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	return &d, nil
}

// --- подачи ---

// PostgresDispatchRepository — подачи поверх database/sql (+ squirrel).
type PostgresDispatchRepository struct {
	db *sql.DB
}

// NewPostgresDispatchRepository создаёт репозиторий подач над готовым *sql.DB.
func NewPostgresDispatchRepository(db *sql.DB) *PostgresDispatchRepository {
	return &PostgresDispatchRepository{db: db}
}

var dispatchColumns = []string{
	"id", "flight_id", "vehicle_id", "driver_id", "status", "dispatched_at", "created_at", "updated_at",
	"coalesce(closed_capacity, (SELECT capacity FROM vehicles WHERE id=dispatches.vehicle_id))", "starts_at", "ends_at", "coalesce(auto_region,'')",
}

func (r *PostgresDispatchRepository) Create(ctx context.Context, d *models.Dispatch) (int64, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	var id int64
	receipt, replay, err := readCommand(ctx, tx, "dispatch.create", struct {
		Flight, Vehicle, Driver int64
		Status                  models.DispatchStatus
		Start, End              *time.Time
	}{d.FlightID, d.VehicleID, d.DriverID, d.Status, d.StartsAt, d.EndsAt}, &id)
	if err != nil || replay {
		return id, err
	}
	capacity, err := lockVehicle(ctx, tx, d.VehicleID)
	if err != nil {
		return 0, err
	}
	if d.Status == models.DispatchDispatched {
		if err := checkRunningResources(ctx, tx, d.VehicleID, d.DriverID, 0); err != nil {
			return 0, err
		}
	}
	if d.Status != models.DispatchCompleted && d.Status != models.DispatchCancelled {
		if err := checkResources(ctx, tx, d.VehicleID, d.DriverID, 0, d.StartsAt, d.EndsAt); err != nil {
			return 0, err
		}
		if err := checkFlightWindow(ctx, tx, d.FlightID, d.StartsAt, d.EndsAt); err != nil {
			return 0, err
		}
	}
	var closedCapacity *int
	if d.Status == models.DispatchCompleted || d.Status == models.DispatchCancelled {
		closedCapacity = &capacity
	}
	status := d.Status
	if status == "" {
		status = models.DispatchPlanned
	}
	query, args, err := builder.Insert("dispatches").
		Columns("flight_id", "vehicle_id", "driver_id", "status", "closed_capacity", "starts_at", "ends_at").
		Values(d.FlightID, d.VehicleID, d.DriverID, status, closedCapacity, d.StartsAt, d.EndsAt).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create dispatch: %w", err)
	}
	return id, receipt.commit(ctx, tx, id)
}

func (r *PostgresDispatchRepository) Get(ctx context.Context, id int64) (*models.Dispatch, error) {
	query, args, err := builder.Select(dispatchColumns...).From("dispatches").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	d, err := scanDispatch(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get dispatch: %w", err)
	}
	return d, nil
}

func (r *PostgresDispatchRepository) ListByFlight(ctx context.Context, flightID int64) ([]models.Dispatch, error) {
	query, args, err := builder.Select(dispatchColumns...).From("dispatches").
		Where(sq.Eq{"flight_id": flightID}).OrderBy("created_at", "id").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list dispatches: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Dispatch
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// UpdateStatus меняет статус подачи для внутренних операций, фиксируя вместимость.
func (r *PostgresDispatchRepository) UpdateStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt *time.Time) error {
	return r.updateStatus(ctx, id, status, dispatchedAt, nil)
}

// TransitionStatus не даёт устаревшей форме изменить подачу.
func (r *PostgresDispatchRepository) TransitionStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt *time.Time, version time.Time) error {
	return r.updateStatus(ctx, id, status, dispatchedAt, &version)
}

func (r *PostgresDispatchRepository) updateStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt, version *time.Time) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	if err := lockDispatchVehicles(ctx, tx, &id, nil); err != nil {
		return err
	}
	var current models.DispatchStatus
	var updated time.Time
	if err := tx.QueryRowContext(ctx, `SELECT status,updated_at FROM dispatches WHERE id=$1 FOR UPDATE`, id).Scan(&current, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if (current == models.DispatchCompleted || current == models.DispatchCancelled) && (status == models.DispatchPlanned || status == models.DispatchDispatched) {
		return ErrDispatchClosed
	}
	if version != nil && (!updated.Equal(*version) || !current.CanTransitionTo(status)) {
		return ErrBookingConflict
	}
	if status == models.DispatchDispatched {
		d, err := tripByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := checkRunningResources(ctx, tx, d.VehicleID, d.DriverID, id); err != nil {
			return err
		}
		if err := checkResources(ctx, tx, d.VehicleID, d.DriverID, id, d.StartsAt, d.EndsAt); err != nil {
			return err
		}
		if err := checkFlightWindow(ctx, tx, d.FlightID, d.StartsAt, d.EndsAt); err != nil {
			return err
		}
	}
	if status == models.DispatchCompleted {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bookings WHERE dispatch_id=$1 AND status IN ('new','confirmed'))`, id).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrPendingPassengers
		}
	}
	if status == models.DispatchCancelled {
		// Триггер журнала сохраняет старое назначение в этой же транзакции.
		if _, err := tx.ExecContext(ctx, `UPDATE bookings SET dispatch_id=NULL,route_position=0,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE dispatch_id=$1 AND status IN ('new','confirmed')`, id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE dispatches d SET status=$2,
		dispatched_at=coalesce($3,dispatched_at),
		closed_capacity=CASE WHEN $2 IN ('completed','cancelled') THEN
		coalesce(closed_capacity,(SELECT capacity FROM vehicles WHERE id=d.vehicle_id)) ELSE NULL END,
		updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, id, status, dispatchedAt)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func scanDispatch(s rowScanner) (*models.Dispatch, error) {
	var (
		d      models.Dispatch
		status string
		disp   sql.NullTime
	)
	if err := s.Scan(&d.ID, &d.FlightID, &d.VehicleID, &d.DriverID, &status, &disp,
		&d.CreatedAt, &d.UpdatedAt, &d.Capacity, &d.StartsAt, &d.EndsAt, &d.AutoRegion); err != nil {
		return nil, err
	}
	d.Status = models.DispatchStatus(status)
	d.DispatchedAt = nullTime(disp)
	return &d, nil
}

// setActive включает/выключает запись парка (машину или водителя) по id,
// освежая updated_at. Общий код для VehicleRepository и DriverRepository.
func setActive(ctx context.Context, db *sql.DB, table string, id int64, active bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	query, args, err := builder.Update(table).
		Set("active", active).
		Set("updated_at", sq.Expr("greatest(clock_timestamp(),updated_at+interval '1 microsecond')")).
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update %s: %w", table, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func checkFleetVersion(ctx context.Context, tx *sql.Tx, table string, id int64, version time.Time) error {
	var current time.Time
	query, args, err := builder.Select("updated_at").From(table).Where(sq.Eq{"id": id}).Suffix("FOR UPDATE").ToSql()
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, query, args...).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !current.Equal(version) {
		return ErrFleetConflict
	}
	return nil
}

// TransitionActive меняет архивное состояние по версии показанной строки.
func (r *PostgresVehicleRepository) TransitionActive(ctx context.Context, id int64, active bool, version time.Time) error {
	return transitionFleetActive(ctx, r.db, "vehicles", id, active, version)
}

// TransitionActive меняет архивное состояние по версии показанной строки.
func (r *PostgresDriverRepository) TransitionActive(ctx context.Context, id int64, active bool, version time.Time) error {
	return transitionFleetActive(ctx, r.db, "drivers", id, active, version)
}

func transitionFleetActive(ctx context.Context, db *sql.DB, table string, id int64, active bool, version time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	if err := checkFleetVersion(ctx, tx, table, id, version); err != nil {
		return err
	}
	query, args, err := builder.Update(table).Set("active", active).Set("updated_at", sq.Expr("greatest(clock_timestamp(),updated_at+interval '1 microsecond')")).Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	return tx.Commit()
}
