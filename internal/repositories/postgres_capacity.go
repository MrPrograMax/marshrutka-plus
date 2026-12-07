package repositories

import (
	"context"
	"database/sql"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrCapacityExceeded означает, что операция превысила бы вместимость подачи.
var ErrCapacityExceeded = errors.New("dispatch capacity exceeded")

// ErrDispatchClosed означает попытку вернуть пассажиров в закрытую подачу.
var ErrDispatchClosed = errors.New("dispatch is closed")

// После общего lockPlanning изменения загрузки блокируют заявку, затем машины
// по ID. SUM при READ COMMITTED видит результат предыдущей транзакции.
func lockBooking(ctx context.Context, tx *sql.Tx, id int64) (*models.Booking, error) {
	query, args, err := builder.Select(bookingColumns...).From("bookings").Where(sq.Eq{"id": id}).Suffix("FOR UPDATE").ToSql()
	if err != nil {
		return nil, err
	}
	b, err := scanBooking(tx.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

func lockDispatchVehicles(ctx context.Context, tx *sql.Tx, oldID, newID *int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM vehicles WHERE id IN
		(SELECT vehicle_id FROM dispatches WHERE id=$1 OR id=$2) ORDER BY id FOR UPDATE`, oldID, newID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
	}
	return rows.Err()
}

func lockVehicle(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var capacity int
	err := tx.QueryRowContext(ctx, `SELECT capacity FROM vehicles WHERE id=$1 FOR UPDATE`, id).Scan(&capacity)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return capacity, err
}

func checkDispatchCapacity(ctx context.Context, tx *sql.Tx, dispatchID, bookingID int64, seats int) error {
	var capacity int
	var used int64
	err := tx.QueryRowContext(ctx, `SELECT coalesce(d.closed_capacity,v.capacity),
		(SELECT coalesce(sum(b.seats),0) FROM bookings b WHERE b.dispatch_id=d.id
		 AND b.id<>$2 AND b.status IN ('new','confirmed','completed'))
		FROM dispatches d JOIN vehicles v ON v.id=d.vehicle_id WHERE d.id=$1`, dispatchID, bookingID).Scan(&capacity, &used)
	if err != nil {
		return err
	}
	if used+int64(seats) > int64(capacity) {
		return ErrCapacityExceeded
	}
	return nil
}

// checkBookingCapacity вызывается под блокировкой заявки и её машины.
// Старый перебор можно уменьшить; изменение контакта не добавляет занятых мест.
func checkBookingCapacity(ctx context.Context, tx *sql.Tx, current *models.Booking, seats int, status models.BookingStatus) error {
	if current.DispatchID == nil {
		return nil
	}
	if status != current.Status && (status == models.StatusNew || status == models.StatusConfirmed) {
		var open bool
		if err := tx.QueryRowContext(ctx, `SELECT status IN ('planned','dispatched') FROM dispatches WHERE id=$1`, *current.DispatchID).Scan(&open); err != nil {
			return err
		}
		if !open {
			return ErrDispatchClosed
		}
	}
	if status.OccupiesSeats() && (!current.Status.OccupiesSeats() || seats > current.Seats) {
		return checkDispatchCapacity(ctx, tx, *current.DispatchID, current.ID, seats)
	}
	return nil
}

// Assign проверяет версию открытой формы и резервирует места атомарно.
// nil снимает назначение; при переносе блокируются обе машины по возрастанию ID.
func (r *PostgresBookingRepository) Assign(ctx context.Context, id int64, dispatchID *int64, version time.Time) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	b, err := lockBooking(ctx, tx, id)
	if err != nil {
		return err
	}
	if !b.UpdatedAt.Equal(version) || (b.Status != models.StatusNew && b.Status != models.StatusConfirmed) {
		return ErrBookingConflict
	}
	if err := lockDispatchVehicles(ctx, tx, b.DispatchID, dispatchID); err != nil {
		return err
	}
	if dispatchID != nil {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT flight_id=$2 AND status IN ('planned','dispatched') FROM dispatches WHERE id=$1`, *dispatchID, b.FlightID).Scan(&valid); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBookingConflict
			}
			return err
		}
		if !valid {
			return ErrBookingConflict
		}
		d, err := tripByID(ctx, tx, *dispatchID)
		if err != nil {
			return err
		}
		if err := checkResources(ctx, tx, d.VehicleID, d.DriverID, d.ID, d.StartsAt, d.EndsAt); err != nil {
			return err
		}
		if err := checkFlightWindow(ctx, tx, b.FlightID, d.StartsAt, d.EndsAt); err != nil {
			return err
		}
		if err := checkPickup(ctx, tx, b.FlightID, dispatchID, b.PickupAt); err != nil {
			return err
		}
		if err := checkDispatchCapacity(ctx, tx, *dispatchID, b.ID, b.Seats); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE bookings SET dispatch_id=$2,route_position=CASE WHEN dispatch_id IS DISTINCT FROM $2 THEN 0 ELSE route_position END,
		updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, id, dispatchID)
	if err != nil {
		return err
	}
	if err := touchTrips(ctx, tx, b.DispatchID, dispatchID); err != nil {
		return err
	}
	return tx.Commit()
}
