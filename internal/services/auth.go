package services

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// ErrInvalidCredentials — неверный логин/пароль или отключённая учётка.
// Один код на все случаи: не раскрываем, что именно не совпало.
var ErrInvalidCredentials = errors.New("неверные учётные данные")

// MinPasswordLen — минимальная длина пароля при заведении учётки и сбросе.
const MinPasswordLen = 6

// userRepository — что AuthService требует от хранилища учёток.
type userRepository interface {
	GetByLogin(ctx context.Context, login string) (*models.User, error)
	Create(ctx context.Context, u *models.User) (int64, error)
	UpdatePasswordHash(ctx context.Context, id int64, hash string) error
}

// AuthService — аутентификация и провижн учётных записей (решение №18).
type AuthService struct {
	users     userRepository
	cost      int
	dummyHash []byte // для сверки при отсутствии пользователя — выравнивает время ответа
}

// NewAuthService создаёт сервис аутентификации.
func NewAuthService(users userRepository) *AuthService {
	// Ошибку игнорируем: bcrypt на валидном cost не падает; dummyHash нужен лишь
	// для постоянного времени сравнения, не для проверки.
	dummy, _ := bcrypt.GenerateFromPassword([]byte("x"), bcrypt.DefaultCost)
	return &AuthService{users: users, cost: bcrypt.DefaultCost, dummyHash: dummy}
}

// Authenticate проверяет логин и пароль, возвращает активного пользователя.
// Любая осечка (нет пользователя, неверный пароль, отключён) → ErrInvalidCredentials.
// Сравнение bcrypt выполняется всегда, включая случай «нет пользователя», чтобы
// по времени ответа нельзя было перебирать существующие логины.
func (s *AuthService) Authenticate(ctx context.Context, login, password string) (*models.User, error) {
	u, err := s.users.GetByLogin(ctx, login)
	if errors.Is(err, repositories.ErrNotFound) {
		_ = bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password))
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return nil, ErrInvalidCredentials
	}
	if !u.Active {
		return nil, ErrInvalidCredentials
	}
	return u, nil
}

// CreateUser заводит учётную запись с захэшированным паролем.
// Валидность роли гарантирует CHECK в схеме; логин и длину пароля проверяем здесь.
func (s *AuthService) CreateUser(ctx context.Context, login, password string, role models.Role, name string) (int64, error) {
	if login == "" {
		return 0, fmt.Errorf("логин обязателен")
	}
	if len(password) < MinPasswordLen {
		return 0, fmt.Errorf("пароль короче %d символов", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return 0, fmt.Errorf("hash password: %w", err)
	}
	return s.users.Create(ctx, &models.User{
		Login:        login,
		PasswordHash: string(hash),
		Role:         role,
		Name:         name,
	})
}

// SetPassword задаёт новый пароль существующей учётке (сброс админом или самим собой).
func (s *AuthService) SetPassword(ctx context.Context, userID int64, password string) error {
	if len(password) < MinPasswordLen {
		return fmt.Errorf("пароль короче %d символов", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	return s.users.UpdatePasswordHash(ctx, userID, string(hash))
}
