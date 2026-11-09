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

func TestConcurrentSuperDeactivation(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewPostgresUserRepository(db)
	a, err := users.Create(ctx, &models.User{Login: "super-a", Role: models.RoleSuper, PasswordHash: "unused"})
	capacityMust(t, err)
	b, err := users.Create(ctx, &models.User{Login: "super-b", Role: models.RoleSuper, PasswordHash: "unused"})
	capacityMust(t, err)
	ids := []int64{a, b}
	results := concurrentCalls(2, func(i int) error {
		return users.SetActive(WithActor(ctx, ids[i]), ids[1-i], false)
	})
	success := 0
	for _, err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("both admins disabled one another: %v", results)
	}
	var active int
	capacityMust(t, db.QueryRow(`SELECT count(*) FROM users WHERE role='super' AND active`).Scan(&active))
	if active != 1 {
		t.Fatalf("active admins=%d", active)
	}
}

func TestUserSecurityVersionAndPermissions(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	users := NewPostgresUserRepository(db)
	owner, err := users.Create(ctx, &models.User{Login: "owner", Role: models.RoleSuper, PasswordHash: "unused"})
	capacityMust(t, err)
	manager, err := users.Create(ctx, &models.User{Login: "manager", Role: models.RoleManager, PasswordHash: "unused"})
	capacityMust(t, err)
	if err := users.SetActive(ctx, owner, false); !errors.Is(err, ErrLastSuper) {
		t.Fatalf("last super: %v", err)
	}
	if _, err := users.Create(WithActor(ctx, manager), &models.User{Login: "escalation", Role: models.RoleSuper, PasswordHash: "unused"}); !errors.Is(err, ErrUserAccess) {
		t.Fatalf("manager elevated privileges: %v", err)
	}
	u, err := users.GetByID(ctx, owner)
	capacityMust(t, err)
	if err := users.UpdatePasswordHash(WithActor(ctx, manager), owner, "new hash"); !errors.Is(err, ErrUserAccess) {
		t.Fatalf("manager changed owner's password: %v", err)
	}
	capacityMust(t, users.UpdatePasswordHash(WithUserVersion(WithActor(ctx, owner), u.UpdatedAt), owner, "new hash"))
	after, err := users.GetByID(ctx, owner)
	capacityMust(t, err)
	if after.SecurityVersion != u.SecurityVersion+1 || !after.UpdatedAt.After(u.UpdatedAt) {
		t.Fatal("password did not advance session/form versions")
	}
	if err := users.UpdatePasswordHash(WithUserVersion(WithActor(ctx, owner), u.UpdatedAt), owner, "stale hash"); !errors.Is(err, ErrUserConflict) {
		t.Fatalf("stale reset: %v", err)
	}
}
