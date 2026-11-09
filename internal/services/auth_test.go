package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// fakeUserRepo — подмена узкого userRepository в памяти (плюс SetActive для
// проверки входа отключённой учётки). Create проставляет active=true, повторяя
// DEFAULT из схемы.
type fakeUserRepo struct {
	byID    map[int64]*models.User
	byLogin map[string]*models.User
	seq     int64
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{byID: map[int64]*models.User{}, byLogin: map[string]*models.User{}}
}

func TestPasswordLengthCountsCharacters(t *testing.T) {
	for _, password := range []string{"ёжик", "1234567"} {
		if !errors.Is(validatePassword(password), ErrPasswordTooShort) {
			t.Fatal("short password accepted")
		}
	}
	if !errors.Is(validatePassword(strings.Repeat("я", 40)), ErrPasswordTooLong) {
		t.Fatal("oversize bcrypt password accepted")
	}
	if err := validatePassword("[test] безопасный пароль"); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeUserRepo) Create(_ context.Context, u *models.User) (int64, error) {
	if _, ok := f.byLogin[u.Login]; ok {
		return 0, errors.New("duplicate login")
	}
	f.seq++
	cp := *u
	cp.ID = f.seq
	cp.Active = true
	f.byID[cp.ID] = &cp
	f.byLogin[cp.Login] = &cp
	return cp.ID, nil
}

func (f *fakeUserRepo) GetByLogin(_ context.Context, login string) (*models.User, error) {
	u, ok := f.byLogin[login]
	if !ok {
		return nil, repositories.ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (f *fakeUserRepo) SetActive(_ context.Context, id int64, active bool) error {
	u, ok := f.byID[id]
	if !ok {
		return repositories.ErrNotFound
	}
	u.Active = active
	return nil
}

func (f *fakeUserRepo) UpdatePasswordHash(_ context.Context, id int64, hash string) error {
	u, ok := f.byID[id]
	if !ok {
		return repositories.ErrNotFound
	}
	u.PasswordHash = hash
	return nil
}

func TestAuthCreateAndAuthenticate(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	auth := NewAuthService(repo)

	id, err := auth.CreateUser(ctx, "manager", "s3cret-pass", models.RoleManager, "Владелец")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// Пароль хранится bcrypt-хэшем, не открытым текстом.
	stored := repo.byID[id]
	if stored.PasswordHash == "s3cret-pass" || !strings.HasPrefix(stored.PasswordHash, "$2") {
		t.Fatalf("пароль должен храниться bcrypt-хэшем, got=%q", stored.PasswordHash)
	}

	// Верные данные → пользователь.
	u, err := auth.Authenticate(ctx, "manager", "s3cret-pass")
	if err != nil {
		t.Fatalf("верный пароль должен пройти: %v", err)
	}
	if u.ID != id || u.Role != models.RoleManager {
		t.Fatalf("вернулся не тот пользователь: %+v", u)
	}

	// Неверный пароль → ErrInvalidCredentials.
	if _, err := auth.Authenticate(ctx, "manager", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("неверный пароль: ожидался ErrInvalidCredentials, got %v", err)
	}

	// Неизвестный логин → ErrInvalidCredentials.
	if _, err := auth.Authenticate(ctx, "нет", "s3cret-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("неизвестный логин: ожидался ErrInvalidCredentials, got %v", err)
	}

	// Отключённая учётка не входит даже с верным паролем.
	if err := repo.SetActive(ctx, id, false); err != nil {
		t.Fatalf("set inactive: %v", err)
	}
	if _, err := auth.Authenticate(ctx, "manager", "s3cret-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("отключённая учётка: ожидался ErrInvalidCredentials, got %v", err)
	}

	// Короткий пароль при создании — ошибка.
	if _, err := auth.CreateUser(ctx, "x", "123", models.RoleOperator, ""); err == nil {
		t.Fatal("короткий пароль должен отклоняться")
	}
}

func TestAuthSetPassword(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	auth := NewAuthService(repo)

	id, err := auth.CreateUser(ctx, "operator", "old-pass", models.RoleOperator, "Оператор")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Слишком короткий новый пароль — отклоняем, хэш не меняем.
	oldHash := repo.byID[id].PasswordHash
	if err := auth.SetPassword(ctx, id, "12345"); err == nil {
		t.Fatal("короткий пароль должен отклоняться")
	}
	if repo.byID[id].PasswordHash != oldHash {
		t.Fatal("при отклонённом пароле хэш не должен меняться")
	}

	// Смена пароля: старый больше не подходит, новый — да.
	if err := auth.SetPassword(ctx, id, "new-pass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	if _, err := auth.Authenticate(ctx, "operator", "old-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("старый пароль не должен подходить после смены")
	}
	if _, err := auth.Authenticate(ctx, "operator", "new-pass"); err != nil {
		t.Fatalf("новый пароль должен подходить: %v", err)
	}
}
