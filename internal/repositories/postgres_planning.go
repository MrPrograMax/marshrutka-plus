package repositories

import (
	"context"
	"database/sql"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrPendingPassengers запрещает завершение подачи без результата по каждому пассажиру.
var ErrPendingPassengers = errors.New("trip still has active bookings")

// ErrResourceBusy означает пересечение занятости машины или водителя.
var ErrResourceBusy = errors.New("vehicle or driver is busy")

// ErrResourceInactive означает, что машина или водитель выведены из работы.
var ErrResourceInactive = errors.New("vehicle or driver is inactive")

// ErrInvalidWindow означает неверный интервал занятости машины.
var ErrInvalidWindow = errors.New("invalid trip time window")

// ErrPickupTime означает время забора вне поездки или после вылета.
var ErrPickupTime = errors.New("pickup time is outside trip or after departure")

// ErrFlightCancelled запрещает новые назначения отменённого авиарейса.
var ErrFlightCancelled = errors.New("flight is cancelled")

// lockPlanning сериализует короткие изменения плана в БД, в том числе пакетный
// автоподбор и ручную замену машины. Всегда берётся ДО блокировок строк.
// Это общий замок для экземпляров приложения; сетевых вызовов внутри нет.
func lockPlanning(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(682043901)`)
	if err != nil {
		return err
	}
	return setAuditActor(ctx, tx)
}

// Версия маршрута меняется и при изменении состава или реквизитов пассажиров.
func touchTrips(ctx context.Context, tx *sql.Tx, first, second *int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE dispatches SET updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1 OR id=$2`, first, second)
	return err
}

func validWindow(start, end *time.Time) bool { return start != nil && end != nil && end.After(*start) }

func checkResources(ctx context.Context, tx *sql.Tx, vehicle, driver, except int64, start, end *time.Time) error {
	if (start == nil) != (end == nil) || (start != nil && !validWindow(start, end)) {
		return ErrInvalidWindow
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT v.active AND d.active FROM vehicles v CROSS JOIN drivers d WHERE v.id=$1 AND d.id=$2`, vehicle, driver).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !active {
		return ErrResourceInactive
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dispatches WHERE id<>$3
  AND status IN ('planned','dispatched') AND (vehicle_id=$1 OR driver_id=$2)
  AND ($4::timestamptz IS NULL OR starts_at IS NULL OR (starts_at<$5 AND ends_at>$4)))`, vehicle, driver, except, start, end).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return ErrResourceBusy
	}
	return nil
}

// При фактическом выезде плановый конец другой поездки не освобождает ресурс.
func checkRunningResources(ctx context.Context, tx *sql.Tx, vehicle, driver, except int64) error {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatches WHERE id<>$3 AND status='dispatched' AND (vehicle_id=$1 OR driver_id=$2))`, vehicle, driver, except).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return ErrResourceBusy
	}
	return nil
}

func checkPickup(ctx context.Context, tx *sql.Tx, flight int64, dispatch *int64, pickup *time.Time) error {
	if pickup == nil {
		return nil
	}
	var direction models.FlightDirection
	var departure time.Time
	if err := tx.QueryRowContext(ctx, `SELECT direction,scheduled_at FROM flights WHERE id=$1`, flight).Scan(&direction, &departure); err != nil {
		return err
	}
	if !direction.ToAirport() || !pickup.Before(departure) {
		return ErrPickupTime
	}
	if dispatch != nil {
		var fits bool
		if err := tx.QueryRowContext(ctx, `SELECT starts_at IS NULL OR ($2>=starts_at AND $2<ends_at) FROM dispatches WHERE id=$1`, *dispatch, *pickup).Scan(&fits); err != nil {
			return err
		}
		if !fits {
			return ErrPickupTime
		}
	}
	return nil
}

func tripByID(ctx context.Context, tx *sql.Tx, id int64) (*models.Dispatch, error) {
	query, args, err := builder.Select(dispatchColumns...).From("dispatches").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	d, err := scanDispatch(tx.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func flightBookings(ctx context.Context, tx *sql.Tx, id int64) ([]models.Booking, error) {
	query, args, err := builder.Select(bookingColumns...).From("bookings").Where(sq.Eq{"flight_id": id}).OrderBy("id").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []models.Booking
	for rows.Next() {
		b, err := scanBooking(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// Edit меняет машину, водителя и занятость открытой подачи, сохраняя пассажиров.
func (r *PostgresDispatchRepository) Edit(ctx context.Context, d *models.Dispatch) error {
	if (d.StartsAt == nil) != (d.EndsAt == nil) || (d.StartsAt != nil && !validWindow(d.StartsAt, d.EndsAt)) {
		return ErrInvalidWindow
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	cur, err := tripByID(ctx, tx, d.ID)
	if err != nil {
		return err
	}
	if !cur.UpdatedAt.Equal(d.UpdatedAt) {
		return ErrBookingConflict
	}
	if cur.Status != models.DispatchPlanned && cur.Status != models.DispatchDispatched {
		return ErrDispatchClosed
	}
	if err := checkResources(ctx, tx, d.VehicleID, d.DriverID, d.ID, d.StartsAt, d.EndsAt); err != nil {
		return err
	}
	if cur.Status == models.DispatchDispatched {
		if err := checkRunningResources(ctx, tx, d.VehicleID, d.DriverID, d.ID); err != nil {
			return err
		}
	}
	if err := checkFlightWindow(ctx, tx, cur.FlightID, d.StartsAt, d.EndsAt); err != nil {
		return err
	}
	var capacity, used int
	if err := tx.QueryRowContext(ctx, `SELECT capacity FROM vehicles WHERE id=$1`, d.VehicleID).Scan(&capacity); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(seats),0) FROM bookings WHERE dispatch_id=$1 AND status IN ('new','confirmed','completed')`, d.ID).Scan(&used); err != nil {
		return err
	}
	if used > capacity {
		return ErrCapacityExceeded
	}
	var outside bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bookings WHERE dispatch_id=$1 AND status IN ('new','confirmed') AND (pickup_at<$2 OR pickup_at >=$3))`, d.ID, d.StartsAt, d.EndsAt).Scan(&outside); err != nil {
		return err
	}
	if outside {
		return ErrPickupTime
	}
	_, err = tx.ExecContext(ctx, `UPDATE dispatches SET vehicle_id=$2,driver_id=$3,starts_at=$4,ends_at=$5,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, d.ID, d.VehicleID, d.DriverID, d.StartsAt, d.EndsAt)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func checkFlightWindow(ctx context.Context, tx *sql.Tx, flight int64, start, end *time.Time) error {
	var direction models.FlightDirection
	var scheduled time.Time
	var status models.FlightStatus
	if err := tx.QueryRowContext(ctx, `SELECT direction,scheduled_at,status FROM flights WHERE id=$1`, flight).Scan(&direction, &scheduled, &status); err != nil {
		return err
	}
	if status == models.FlightCancelled {
		return ErrFlightCancelled
	}
	// Конкретный запас до вылета задаёт оператор. Резерв машины должен заканчиваться до вылета.
	if direction.ToAirport() && end != nil && !end.Before(scheduled) {
		return ErrInvalidWindow
	}
	return nil
}

// AllocationResult — итог автоподбора; нераспределённые заявки сохраняются.
type AllocationResult struct {
	Assigned, Created int
	SearchLimited     bool
	Pending           []int64
}

type allocationTrip struct {
	d      models.Dispatch
	used   int
	region models.Region
	mixed  bool
}

// AutoAllocate распределяет только неназначенные заявки, без дробления групп и
// смешивания авиарейсов. В аэропорт разрешён добор по районам вдоль трассы.
// Любая другая открытая поездка резервирует ресурс
// до завершения/отмены. Все изменения сохраняются одной транзакцией.
func (r *PostgresDispatchRepository) AutoAllocate(ctx context.Context, flight int64) (AllocationResult, error) {
	result := AllocationResult{}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return result, err
	}
	receipt, replay, err := readCommand(ctx, tx, "dispatch.allocate", flight, &result)
	if err != nil || replay {
		return result, err
	}
	if err := checkFlightWindow(ctx, tx, flight, nil, nil); err != nil {
		return result, err
	}
	var direction models.FlightDirection
	if err := tx.QueryRowContext(ctx, `SELECT direction FROM flights WHERE id=$1`, flight).Scan(&direction); err != nil {
		return result, err
	}
	bookings, err := flightBookings(ctx, tx, flight)
	if err != nil {
		return result, err
	}
	query, args, err := builder.Select(dispatchColumns...).From("dispatches").Where(sq.Eq{"flight_id": flight}).OrderBy("id").ToSql()
	if err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return result, err
	}
	var trips []*allocationTrip
	usedVehicles := map[int64]bool{}
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			_ = rows.Close()
			return result, err
		}
		if d.Status == models.DispatchPlanned || d.Status == models.DispatchDispatched {
			usedVehicles[d.VehicleID] = true
		}
		trips = append(trips, &allocationTrip{d: *d, region: d.AutoRegion})
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return result, err
	}
	for _, b := range bookings {
		if b.DispatchID != nil && b.Status.OccupiesSeats() {
			for _, trip := range trips {
				if trip.d.ID == *b.DispatchID {
					trip.used += b.Seats
					if trip.region != "" && trip.region != b.Region {
						trip.mixed = true
					}
					trip.region = b.Region
				}
			}
		}
	}
	var available []allocationTrip
	for _, trip := range trips {
		if trip.d.Status != models.DispatchPlanned || trip.used >= trip.d.Capacity || (!direction.ToAirport() && trip.mixed) {
			continue
		}
		if err := checkResources(ctx, tx, trip.d.VehicleID, trip.d.DriverID, trip.d.ID, nil, nil); err != nil {
			if errors.Is(err, ErrResourceBusy) || errors.Is(err, ErrResourceInactive) {
				continue
			}
			return result, err
		}
		available = append(available, *trip)
	}
	// Только заранее привязанные активные водители: случайного водителя не выбираем.
	rows, err = tx.QueryContext(ctx, `SELECT v.id,v.capacity,v.default_driver_id FROM vehicles v JOIN drivers dr ON dr.id=v.default_driver_id WHERE v.active AND dr.active ORDER BY v.capacity DESC,v.id`)
	if err != nil {
		return result, err
	}
	var candidates []models.Dispatch
	for rows.Next() {
		d := models.Dispatch{FlightID: flight, Status: models.DispatchPlanned}
		if err := rows.Scan(&d.VehicleID, &d.Capacity, &d.DriverID); err != nil {
			_ = rows.Close()
			return result, err
		}
		candidates = append(candidates, d)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return result, err
	}
	for _, d := range candidates {
		if usedVehicles[d.VehicleID] {
			continue
		}
		if err := checkResources(ctx, tx, d.VehicleID, d.DriverID, 0, nil, nil); err != nil {
			if errors.Is(err, ErrResourceBusy) || errors.Is(err, ErrResourceInactive) {
				continue
			}
			return result, err
		}
		available = append(available, allocationTrip{d: d})
	}
	var pending []models.Booking
	for _, b := range bookings {
		if b.DispatchID == nil && (b.Status == models.StatusNew || b.Status == models.StatusConfirmed) {
			pending = append(pending, b)
		}
	}
	sortAllocationBookings(pending, direction)
	choices, limited, err := planAllocation(ctx, pending, available, direction)
	if err != nil {
		return result, err
	}
	result.SearchLimited = limited
	touched := map[int64]bool{}
	for i, b := range pending {
		if choices[i] < 0 {
			result.Pending = append(result.Pending, b.ID)
			continue
		}
		d := &available[choices[i]].d
		if d.ID == 0 {
			if err := tx.QueryRowContext(ctx, `INSERT INTO dispatches(flight_id,vehicle_id,driver_id,auto_region) VALUES($1,$2,$3,$4) RETURNING id`, flight, d.VehicleID, d.DriverID, b.Region).Scan(&d.ID); err != nil {
				return result, err
			}
			result.Created++
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bookings SET dispatch_id=$2,route_position=0,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, b.ID, d.ID); err != nil {
			return result, err
		}
		touched[d.ID] = true
		result.Assigned++
	}
	for id := range touched {
		if err := touchTrips(ctx, tx, &id, nil); err != nil {
			return result, err
		}
	}
	if err := receipt.commit(ctx, tx, result); err != nil {
		return AllocationResult{}, err
	}
	return result, nil
}

// MoveStop меняет порядок остановок по версии открытого маршрута.
func (r *PostgresDispatchRepository) MoveStop(ctx context.Context, dispatch, booking int64, step int, version time.Time) error {
	if step != -1 && step != 1 {
		return ErrBookingConflict
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	d, err := tripByID(ctx, tx, dispatch)
	if err != nil {
		return err
	}
	if !d.UpdatedAt.Equal(version) {
		return ErrBookingConflict
	}
	if d.Status != models.DispatchPlanned && d.Status != models.DispatchDispatched {
		return ErrDispatchClosed
	}
	bookings, err := flightBookings(ctx, tx, d.FlightID)
	if err != nil {
		return err
	}
	var stops []models.Booking
	for _, b := range bookings {
		if b.DispatchID != nil && *b.DispatchID == dispatch && b.Status.OccupiesSeats() {
			stops = append(stops, b)
		}
	}
	var direction models.FlightDirection
	if err := tx.QueryRowContext(ctx, `SELECT direction FROM flights WHERE id=$1`, d.FlightID).Scan(&direction); err != nil {
		return err
	}
	models.SortStops(stops, direction)
	index := -1
	for i, b := range stops {
		if b.ID == booking {
			index = i
			break
		}
	}
	if index < 0 {
		return ErrNotFound
	}
	next := index + step
	if next < 0 || next >= len(stops) {
		return nil
	}
	stops[index], stops[next] = stops[next], stops[index]
	for i, b := range stops {
		if _, err := tx.ExecContext(ctx, `UPDATE bookings SET route_position=$2,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, b.ID, i+1); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dispatches SET updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, dispatch); err != nil {
		return err
	}
	return tx.Commit()
}
