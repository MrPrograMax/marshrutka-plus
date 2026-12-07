package repositories

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrUserConflict означает, что доступ или пароль уже изменён другой командой.
var ErrUserConflict = errors.New("user changed since form was opened")

// ErrUserAccess означает отсутствие действующих прав на управление учётной записью.
var ErrUserAccess = errors.New("user management access denied")

// ErrLastSuper запрещает оставлять систему без активного суперпользователя.
var ErrLastSuper = errors.New("cannot disable last active super")

// ErrDuplicateLogin означает, что логин уже занят.
var ErrDuplicateLogin = errors.New("login already exists")

type userVersionKey struct{}

// WithUserVersion добавляет версию открытой формы к команде управления сотрудником.
func WithUserVersion(ctx context.Context, version time.Time) context.Context {
	return context.WithValue(ctx, userVersionKey{}, version)
}

func checkUserActor(ctx context.Context, tx *sql.Tx, target int64, role models.Role, ownPassword bool) error {
	id, _ := ctx.Value(actorKey{}).(int64)
	if id == 0 {
		return nil
	} // создание первой учётной записи из CLI
	var actor models.Role
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT role,active FROM users WHERE id=$1`, id).Scan(&actor, &active)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !active) {
		return ErrUserAccess
	}
	if err != nil {
		return err
	}
	if ownPassword && id == target {
		return nil
	}
	if actor == models.RoleSuper || (actor == models.RoleManager && (role == models.RoleOperator || role == models.RoleDriver)) {
		return nil
	}
	return ErrUserAccess
}

func (r *PostgresUserRepository) changeAccess(ctx context.Context, id int64, active *bool, password *string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	var role models.Role
	var current bool
	var updated time.Time
	err = tx.QueryRowContext(ctx, `SELECT role,active,updated_at FROM users WHERE id=$1 FOR UPDATE`, id).Scan(&role, &current, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := checkUserActor(ctx, tx, id, role, password != nil); err != nil {
		return err
	}
	if version, ok := ctx.Value(userVersionKey{}).(time.Time); ok && !updated.Equal(version) {
		return ErrUserConflict
	}
	if active != nil {
		actor, _ := ctx.Value(actorKey{}).(int64)
		if !*active && actor == id {
			return ErrUserAccess
		}
		if !*active && current && role == models.RoleSuper {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE active AND role='super'`).Scan(&count); err != nil {
				return err
			}
			if count <= 1 {
				return ErrLastSuper
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET active=$2 WHERE id=$1 AND active IS DISTINCT FROM $2`, id, *active); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash=$2 WHERE id=$1`, id, *password); err != nil {
			return err
		}
	}
	return tx.Commit()
}
