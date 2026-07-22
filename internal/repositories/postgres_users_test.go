package repositories

import (
	"context"
	"errors"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestUserRepository(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewPostgresUserRepository(db)

	id, err := users.Create(ctx, &models.User{
		Login:        "operator1",
		PasswordHash: "$2a$10$hashplaceholder",
		Role:         models.RoleOperator,
		Name:         "Оператор Смена",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// Новая учётка активна по умолчанию (DEFAULT true).
	byID, err := users.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("get by id: %v", err)
	}
	if byID.Login != "operator1" || byID.Role != models.RoleOperator || !byID.Active {
		t.Fatalf("неверные данные пользователя: %+v", byID)
	}

	byLogin, err := users.GetByLogin(ctx, "operator1")
	if err != nil {
		t.Fatalf("get by login: %v", err)
	}
	if byLogin.ID != id || byLogin.PasswordHash != "$2a$10$hashplaceholder" {
		t.Fatalf("get by login вернул не то: %+v", byLogin)
	}

	// Логин уникален.
	if _, err := users.Create(ctx, &models.User{Login: "operator1", PasswordHash: "x", Role: models.RoleOperator}); err == nil {
		t.Fatal("повторный логин должен отклоняться UNIQUE")
	}

	if err := users.SetActive(ctx, id, false); err != nil {
		t.Fatalf("set inactive: %v", err)
	}
	if u, _ := users.GetByID(ctx, id); u.Active {
		t.Fatal("учётка должна была стать неактивной")
	}

	if err := users.UpdatePasswordHash(ctx, id, "$2a$10$newhashvalue"); err != nil {
		t.Fatalf("update password: %v", err)
	}
	if u, _ := users.GetByID(ctx, id); u.PasswordHash != "$2a$10$newhashvalue" {
		t.Fatal("хэш пароля должен обновиться")
	}

	list, err := users.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("список пользователей: %v, len=%d", err, len(list))
	}

	if _, err := users.GetByLogin(ctx, "нет-такого"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ожидался ErrNotFound, получено: %v", err)
	}
}
