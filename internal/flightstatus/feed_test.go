package flightstatus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type sourceFunc func(context.Context) ([]Arrival, error)

func (f sourceFunc) Arrivals(ctx context.Context) ([]Arrival, error) { return f(ctx) }

func TestFeedKeepsLastSuccessOnFailure(t *testing.T) {
	rows := []Arrival{{Airline: "S7", Number: "2581"}}
	var sourceErr error
	feed := NewFeed(sourceFunc(func(context.Context) ([]Arrival, error) { return rows, sourceErr }))
	if _, err := feed.Arrivals(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := feed.Snapshot()
	if first.UpdatedAt.IsZero() || first.Failed || len(first.Arrivals) != 1 {
		t.Fatalf("first successful update: %+v", first)
	}
	sourceErr = errors.New("source unavailable")
	if _, err := feed.Arrivals(context.Background()); err == nil {
		t.Fatal("caller must receive the source failure")
	}
	stale := feed.Snapshot()
	if !stale.Failed || !stale.UpdatedAt.Equal(first.UpdatedAt) || len(stale.Arrivals) != 1 {
		t.Fatalf("lost last successful data: %+v", stale)
	}
	stale.Arrivals[0].Number = "changed"
	if feed.Snapshot().Arrivals[0].Number != "2581" {
		t.Fatal("snapshot shares mutable slice with feed")
	}
	rows, sourceErr = nil, nil
	if _, err := feed.Arrivals(context.Background()); err != nil {
		t.Fatal(err)
	}
	if recovered := feed.Snapshot(); recovered.Failed || len(recovered.Arrivals) != 0 {
		t.Fatalf("valid empty response must clear stale data: %+v", recovered)
	}
}

func TestFeedClearsFlightsWhenSourceReportsNone(t *testing.T) {
	const noArrivals = `<h3>В ближайшее время прибывающих рейсов не ожидается<br></h3>`
	const noDepartures = `<h3>В ближайшее время отправлений не ожидается<br></h3>`
	for name, emptyBody := range map[string]string{
		"arrivals": noArrivals, "departures": noDepartures, "all": noArrivals + noDepartures,
	} {
		t.Run(name, func(t *testing.T) {
			body := `<table><tr><td>Уточните позже</td><td>Y7 4012</td><td>Уфа</td><td>29 октября 19:45</td></tr></table>`
			feed := NewFeed(sourceFunc(func(context.Context) ([]Arrival, error) {
				return parseArrivals(body, time.Now())
			}))
			if _, err := feed.Arrivals(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(feed.Snapshot().Arrivals) != 1 {
				t.Fatal("fixture flight not cached")
			}
			body = emptyBody
			if _, err := feed.Arrivals(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := feed.Snapshot(); got.Failed || len(got.Arrivals) != 0 || got.UpdatedAt.IsZero() {
				t.Fatal("empty board must replace the old cached flight")
			}
		})
	}
}

func TestFeedConcurrentReaders(t *testing.T) {
	feed := NewFeed(fakeBoard{arrivals: []Arrival{{Airline: "S7", Number: "2581"}}})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				_ = feed.Snapshot()
			}
		})
	}
	for range 100 {
		if _, err := feed.Arrivals(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}
