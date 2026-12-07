package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// Compile-time проверка соответствия контракту.
var _ UserRepository = (*PostgresUserRepository)(nil)

// PostgresUserRepository — учётные записи поверх database/sql (+ squirrel).
type PostgresUserRepository struct {
	db *sql.DB
}

// NewPostgresUserRepository создаёт репозиторий пользователей над готовым *sql.DB.
func NewPostgresUserRepository(db *sql.DB) *PostgresUserRepository {
	return &PostgresUserRepository{db: db}
}

var userColumns = []string{"id", "login", "password_hash", "role", "name", "active", "created_at", "updated_at", "security_version"}

// Create сохраняет пользователя. active не вставляется — новая учётка активна
// по умолчанию (DEFAULT true в схеме).
func (r *PostgresUserRepository) Create(ctx context.Context, u *models.User) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	if err := checkUserActor(ctx, tx, 0, u.Role, false); err != nil {
		return 0, err
	}

	query, args, err := builder.Insert("users").
		Columns("login", "password_hash", "role", "name").
		Values(u.Login, u.PasswordHash, u.Role, u.Name).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return 0, ErrDuplicateLogin
		}
		return 0, fmt.Errorf("create user: %w", err)
	}
	return id, tx.Commit()
}

func (r *PostgresUserRepository) GetByLogin(ctx context.Context, login string) (*models.User, error) {
	return r.getBy(ctx, sq.Eq{"login": login})
}

func (r *PostgresUserRepository) GetByID(ctx context.Context, id int64) (*models.User, error) {
	return r.getBy(ctx, sq.Eq{"id": id})
}

func (r *PostgresUserRepository) getBy(ctx context.Context, where sq.Eq) (*models.User, error) {
	query, args, err := builder.Select(userColumns...).From("users").Where(where).ToSql()
	if err != nil {
		return nil, err
	}
	u, err := scanUser(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

func (r *PostgresUserRepository) List(ctx context.Context) ([]models.User, error) {
	query, args, err := builder.Select(userColumns...).From("users").OrderBy("login").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (r *PostgresUserRepository) SetActive(ctx context.Context, id int64, active bool) error {
	return r.changeAccess(ctx, id, &active, nil)
}

func (r *PostgresUserRepository) UpdatePasswordHash(ctx context.Context, id int64, hash string) error {
	return r.changeAccess(ctx, id, nil, &hash)
}

func scanUser(s rowScanner) (*models.User, error) {
	var (
		u    models.User
		role string
	)
	if err := s.Scan(&u.ID, &u.Login, &u.PasswordHash, &role, &u.Name, &u.Active,
		&u.CreatedAt, &u.UpdatedAt, &u.SecurityVersion); err != nil {
		return nil, err
	}
	u.Role = models.Role(role)
	return &u, nil
}
