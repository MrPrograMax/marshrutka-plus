package repositories

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
)

type actorKey struct{}

// WithActor связывает изменения в БД с вошедшим сотрудником; ID не берётся из формы.
func WithActor(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, actorKey{}, id)
}

func setAuditActor(ctx context.Context, tx *sql.Tx) error {
	id, _ := ctx.Value(actorKey{}).(int64)
	actor := ""
	if id > 0 {
		actor = strconv.FormatInt(id, 10)
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config('app.actor_id',$1,true)`, actor)
	return err
}

// AuditEvent — сохранённое изменение данных в той же транзакции, что и команда.
type AuditEvent struct {
	ID, EntityID             int64
	Entity, Actor, Operation string
	Before, After            map[string]any
	CreatedAt                time.Time
}

// AuditRepository читает журнал по рейсу (включая заявки и подачи) либо записи парка.
type AuditRepository interface {
	List(ctx context.Context, entity string, id, before int64) ([]AuditEvent, error)
}

// PostgresAuditRepository — чтение журнала изменений из PostgreSQL.
type PostgresAuditRepository struct{ db *sql.DB }

// NewPostgresAuditRepository создаёт репозиторий журнала.
func NewPostgresAuditRepository(db *sql.DB) *PostgresAuditRepository {
	return &PostgresAuditRepository{db: db}
}

// List возвращает не более 51 записи: последняя позволяет показать следующую страницу.
func (r *PostgresAuditRepository) List(ctx context.Context, entity string, id, before int64) ([]AuditEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.id,a.entity_type,a.entity_id,coalesce(nullif(u.name,''),u.login,'Система'),a.operation,a.before_data,a.after_data,a.created_at
	FROM audit_events a LEFT JOIN users u ON u.id=a.actor_id
	WHERE (($1='flights' AND a.flight_id=$2) OR (a.entity_type=$1 AND a.entity_id=$2)) AND ($3::bigint=0 OR a.id<$3)
	ORDER BY a.id DESC LIMIT 51`, entity, id, before)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEvent
	for rows.Next() {
		var e AuditEvent
		var old, current []byte
		if err := rows.Scan(&e.ID, &e.Entity, &e.EntityID, &e.Actor, &e.Operation, &old, &current, &e.CreatedAt); err != nil {
			return nil, err
		}
		if len(old) > 0 {
			if err := json.Unmarshal(old, &e.Before); err != nil {
				return nil, err
			}
		}
		if len(current) > 0 {
			if err := json.Unmarshal(current, &e.After); err != nil {
				return nil, err
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
