-- Только агрегаты, без персональных данных. Ненулевое значение требует сверки перед запуском.
SELECT 'overfull_dispatches', count(*) FROM (
    SELECT d.id FROM dispatches d JOIN vehicles v ON v.id=d.vehicle_id
    JOIN bookings b ON b.dispatch_id=d.id AND b.status IN ('new','confirmed','completed')
    GROUP BY d.id,v.capacity HAVING sum(b.seats)>coalesce(d.closed_capacity,v.capacity)
) violations
UNION ALL
SELECT 'active_bookings_in_closed_dispatches', count(*) FROM bookings b JOIN dispatches d ON d.id=b.dispatch_id
WHERE b.status IN ('new','confirmed') AND d.status IN ('completed','cancelled')
UNION ALL
SELECT 'duplicate_running_vehicle', count(*) FROM (SELECT vehicle_id FROM dispatches WHERE status='dispatched' GROUP BY vehicle_id HAVING count(*)>1) violations
UNION ALL
SELECT 'duplicate_running_driver', count(*) FROM (SELECT driver_id FROM dispatches WHERE status='dispatched' GROUP BY driver_id HAVING count(*)>1) violations
UNION ALL
SELECT 'missing_active_super', CASE WHEN EXISTS(SELECT 1 FROM users WHERE role='super' AND active) THEN 0 ELSE 1 END
UNION ALL
SELECT 'pickup_after_departure', count(*) FROM bookings b JOIN flights f ON f.id=b.flight_id
WHERE f.direction='departure' AND b.pickup_at>=f.scheduled_at AND b.status IN ('new','confirmed')
ORDER BY 1;
