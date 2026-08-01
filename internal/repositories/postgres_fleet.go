package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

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

var vehicleColumns = []string{"id", "plate", "name", "capacity", "active", "created_at", "updated_at"}

// Create сохраняет машину. Поле active не вставляется — новая машина активна
// по умолчанию (DEFAULT true в схеме); вывести из парка можно через SetActive.
func (r *PostgresVehicleRepository) Create(ctx context.Context, v *models.Vehicle) (int64, error) {
	query, args, err := builder.Insert("vehicles").
		Columns("plate", "name", "capacity").
		Values(v.Plate, v.Name, v.Capacity).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create vehicle: %w", err)
	}
	return id, nil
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
	if err := s.Scan(&v.ID, &v.Plate, &v.Name, &v.Capacity, &v.Active, &v.CreatedAt, &v.UpdatedAt); err != nil {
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

// Create сохраняет водителя. Поле active не вставляется — новый водитель активен
// по умолчанию (DEFAULT true в схеме).
func (r *PostgresDriverRepository) Create(ctx context.Context, d *models.Driver) (int64, error) {
	query, args, err := builder.Insert("drivers").
		Columns("name", "phone").
		Values(d.Name, d.Phone).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create driver: %w", err)
	}
	return id, nil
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
}

func (r *PostgresDispatchRepository) Create(ctx context.Context, d *models.Dispatch) (int64, error) {
	status := d.Status
	if status == "" {
		status = models.DispatchPlanned
	}
	query, args, err := builder.Insert("dispatches").
		Columns("flight_id", "vehicle_id", "driver_id", "status").
		Values(d.FlightID, d.VehicleID, d.DriverID, status).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create dispatch: %w", err)
	}
	return id, nil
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

// UpdateStatus меняет статус подачи; при dispatchedAt != nil проставляет время подачи.
func (r *PostgresDispatchRepository) UpdateStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt *time.Time) error {
	upd := builder.Update("dispatches").
		Set("status", status).
		Set("updated_at", sq.Expr("now()"))
	if dispatchedAt != nil {
		upd = upd.Set("dispatched_at", *dispatchedAt)
	}
	query, args, err := upd.Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update dispatch status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanDispatch(s rowScanner) (*models.Dispatch, error) {
	var (
		d      models.Dispatch
		status string
		disp   sql.NullTime
	)
	if err := s.Scan(&d.ID, &d.FlightID, &d.VehicleID, &d.DriverID, &status, &disp,
		&d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	d.Status = models.DispatchStatus(status)
	d.DispatchedAt = nullTime(disp)
	return &d, nil
}

// setActive включает/выключает запись парка (машину или водителя) по id,
// освежая updated_at. Общий код для VehicleRepository и DriverRepository.
func setActive(ctx context.Context, db *sql.DB, table string, id int64, active bool) error {
	query, args, err := builder.Update(table).
		Set("active", active).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update %s: %w", table, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
