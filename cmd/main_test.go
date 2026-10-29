package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthRequiresDatabase(t *testing.T) {
	db, err := sql.Open("pgx", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []*sql.DB{nil, db} {
		w := httptest.NewRecorder()
		healthz(unavailable)(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("без доступной БД /healthz вернул %d", w.Code)
		}
	}
}
