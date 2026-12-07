package repositories

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrBookingConflict означает, что заявка изменена после открытия формы.
var ErrBookingConflict = errors.New("booking changed since the form was opened")

// ErrCorrectionReason означает отсутствие причины исправления статуса.
var ErrCorrectionReason = errors.New("status correction requires a reason of 1 to 500 characters")

// TransitionStatus не даёт запоздавшему действию перезаписать уже исправленный статус.
func (r *PostgresBookingRepository) TransitionStatus(ctx context.Context, id int64, from, to models.BookingStatus, version time.Time) error {
	if !from.CanTransitionTo(to) {
		return errors.New("invalid booking transition")
	}
	return r.updateStatus(ctx, id, &version, from, to)
}

func (r *PostgresBookingRepository) updateStatus(ctx context.Context, id int64, version *time.Time, from, to models.BookingStatus) error {
	if !to.Valid() {
		return errors.New("invalid booking status")
	}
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
	if version != nil && (!b.UpdatedAt.Equal(*version) || b.Status != from) {
		return ErrBookingConflict
	}
	if err := lockDispatchVehicles(ctx, tx, b.DispatchID, nil); err != nil {
		return err
	}
	if err := checkBookingCapacity(ctx, tx, b, b.Seats, to); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE bookings SET status=$2,
		updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, id, to)
	if err != nil {
		return err
	}
	if err := touchTrips(ctx, tx, b.DispatchID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// Edit атомарно сохраняет реквизиты и историю исправления, не меняя рейс или назначение.
func (r *PostgresBookingRepository) Edit(ctx context.Context, b *models.Booking, actorID int64, reason string) error {
	if !b.Status.Valid() {
		return errors.New("invalid booking status")
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	current, err := lockBooking(ctx, tx, b.ID)
	if err != nil {
		return err
	}
	if !current.UpdatedAt.Equal(b.UpdatedAt) {
		return ErrBookingConflict
	}
	if err := lockDispatchVehicles(ctx, tx, current.DispatchID, nil); err != nil {
		return err
	}
	if err := checkBookingCapacity(ctx, tx, current, b.Seats, b.Status); err != nil {
		return err
	}
	if err := checkPickup(ctx, tx, current.FlightID, current.DispatchID, b.PickupAt); err != nil {
		return err
	}
	if current.Status != b.Status {
		reason = strings.TrimSpace(reason)
		if reason == "" || utf8.RuneCountInString(reason) > 500 {
			return ErrCorrectionReason
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO booking_status_corrections
			(booking_id, actor_id, from_status, to_status, reason) VALUES ($1,$2,$3,$4,$5)`, b.ID, actorID, current.Status, b.Status, reason)
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE bookings SET customer_name=$2, phone=$3, dropoff_address=$4,
		seats=$5, region=$6, status=$7, pickup_at=$8, updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`,
		b.ID, b.CustomerName, b.Phone, b.DropoffAddr, b.Seats, b.Region, b.Status, b.PickupAt)
	if err != nil {
		return err
	}
	if err := touchTrips(ctx, tx, current.DispatchID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// StatusCorrections читает историю исправлений, начиная с последнего.
func (r *PostgresBookingRepository) StatusCorrections(ctx context.Context, id int64) ([]models.BookingStatusCorrection, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.from_status, c.to_status, coalesce(nullif(u.name,''),u.login), c.reason, c.created_at
		FROM booking_status_corrections c JOIN users u ON u.id=c.actor_id WHERE c.booking_id=$1 ORDER BY c.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.BookingStatusCorrection
	for rows.Next() {
		var c models.BookingStatusCorrection
		if err := rows.Scan(&c.From, &c.To, &c.Actor, &c.Reason, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
