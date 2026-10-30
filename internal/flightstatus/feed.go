package flightstatus

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Snapshot — последнее полученное табло и результат последней попытки обновления.
type Snapshot struct {
	Arrivals  []Arrival
	UpdatedAt time.Time
	Failed    bool
}

// Feed сохраняет табло для панели; запросы пользователей не обращаются к аэропорту.
// Обновляется тем же фоновым опросом, который синхронизирует рейсы с заявками.
type Feed struct {
	source Board
	mu     sync.RWMutex
	latest Snapshot
}

// NewFeed создаёт общее хранилище последнего ответа табло.
func NewFeed(source Board) *Feed { return &Feed{source: source} }

// Arrivals запрашивает источник и сохраняет ответ. При ошибке предыдущие данные остаются.
func (f *Feed) Arrivals(ctx context.Context) ([]Arrival, error) {
	arrivals, err := f.source.Arrivals(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latest.Failed = err != nil
	if err == nil {
		f.latest.Arrivals = slices.Clone(arrivals)
		f.latest.UpdatedAt = time.Now()
	}
	return arrivals, err
}

// Snapshot возвращает копию последнего табло без сетевого запроса.
func (f *Feed) Snapshot() Snapshot {
	f.mu.RLock()
	defer f.mu.RUnlock()
	snapshot := f.latest
	snapshot.Arrivals = slices.Clone(snapshot.Arrivals)
	return snapshot
}
