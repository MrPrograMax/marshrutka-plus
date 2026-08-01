package web

import (
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// Иерархия управления учётками (решение №18) — контракт безопасности.
func TestCanManage(t *testing.T) {
	allowed := []struct{ actor, target models.Role }{
		{models.RoleSuper, models.RoleSuper},
		{models.RoleSuper, models.RoleManager},
		{models.RoleSuper, models.RoleOperator},
		{models.RoleSuper, models.RoleDriver},
		{models.RoleManager, models.RoleOperator},
		{models.RoleManager, models.RoleDriver},
	}
	for _, c := range allowed {
		if !canManage(c.actor, c.target) {
			t.Errorf("%s должен управлять %s", c.actor, c.target)
		}
	}

	denied := []struct{ actor, target models.Role }{
		{models.RoleManager, models.RoleSuper},   // менеджер не трогает суперов
		{models.RoleManager, models.RoleManager}, // и других менеджеров
		{models.RoleOperator, models.RoleOperator},
		{models.RoleOperator, models.RoleDriver},
		{models.RoleDriver, models.RoleDriver},
	}
	for _, c := range denied {
		if canManage(c.actor, c.target) {
			t.Errorf("%s не должен управлять %s", c.actor, c.target)
		}
	}
}

func TestAssignableRoles(t *testing.T) {
	if got := assignableRoles(models.RoleSuper); len(got) != 4 {
		t.Errorf("супер должен назначать 4 роли, получено %d", len(got))
	}
	mgr := assignableRoles(models.RoleManager)
	if len(mgr) != 2 {
		t.Fatalf("менеджер должен назначать 2 роли, получено %d", len(mgr))
	}
	for _, r := range mgr {
		if r == models.RoleSuper || r == models.RoleManager {
			t.Errorf("менеджер не должен назначать роль %s", r)
		}
	}
	if assignableRoles(models.RoleOperator) != nil {
		t.Error("оператор не назначает роли")
	}
}
