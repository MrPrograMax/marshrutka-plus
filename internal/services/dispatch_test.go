package services

import (
	"context"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// fakeDispatchRepo — минимальная подмена DispatchRepository для проверки FSM
// без БД: хранит одну подачу и запоминает аргументы последнего UpdateStatus.
type fakeDispatchRepo struct {
	cur          models.Dispatch
	gotStatus    models.DispatchStatus
	gotDispAt    *time.Time
	updateCalled bool
}

func (f *fakeDispatchRepo) Create(context.Context, *models.Dispatch) (int64, error) { return 1, nil }
func (f *fakeDispatchRepo) Get(context.Context, int64) (*models.Dispatch, error) {
	d := f.cur
	return &d, nil
}
func (f *fakeDispatchRepo) ListByFlight(context.Context, int64) ([]models.Dispatch, error) {
	return nil, nil
}
func (f *fakeDispatchRepo) UpdateStatus(_ context.Context, _ int64, status models.DispatchStatus, dispatchedAt *time.Time) error {
	f.updateCalled = true
	f.gotStatus = status
	f.gotDispAt = dispatchedAt
	return nil
}

func TestDispatchSetStatus(t *testing.T) {
	ctx := context.Background()

	// planned → dispatched: разрешено и проставляет dispatched_at.
	repo := &fakeDispatchRepo{cur: models.Dispatch{ID: 1, Status: models.DispatchPlanned}}
	svc := NewDispatchService(repo, nil)
	if err := svc.SetStatus(ctx, 1, models.DispatchDispatched); err != nil {
		t.Fatalf("planned → dispatched должно быть разрешено: %v", err)
	}
	if !repo.updateCalled || repo.gotStatus != models.DispatchDispatched {
		t.Fatalf("ожидалось обновление статуса в dispatched, got=%q called=%v", repo.gotStatus, repo.updateCalled)
	}
	if repo.gotDispAt == nil {
		t.Fatal("при переходе в «подана» должно проставляться dispatched_at")
	}

	// dispatched → completed: разрешено, dispatched_at не трогаем.
	repo = &fakeDispatchRepo{cur: models.Dispatch{ID: 1, Status: models.DispatchDispatched}}
	svc = NewDispatchService(repo, nil)
	if err := svc.SetStatus(ctx, 1, models.DispatchCompleted); err != nil {
		t.Fatalf("dispatched → completed должно быть разрешено: %v", err)
	}
	if repo.gotDispAt != nil {
		t.Fatal("при завершении dispatched_at не должно перезаписываться")
	}

	// planned → completed: запрещено, БД не трогаем.
	repo = &fakeDispatchRepo{cur: models.Dispatch{ID: 1, Status: models.DispatchPlanned}}
	svc = NewDispatchService(repo, nil)
	if err := svc.SetStatus(ctx, 1, models.DispatchCompleted); err == nil {
		t.Fatal("planned → completed должно быть отклонено")
	}
	if repo.updateCalled {
		t.Fatal("при недопустимом переходе UpdateStatus вызываться не должен")
	}
}
