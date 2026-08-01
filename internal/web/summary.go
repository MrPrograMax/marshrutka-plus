package web

import (
	"net/http"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
)

type summaryData struct {
	page
	S       *analytics.Summary
	FromISO string
	ToISO   string
}

// summary — сводка владельца за период (по умолчанию последние 30 дней).
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	now := time.Now().In(krat)
	from := now.AddDate(0, 0, -29)
	to := now
	if q := r.URL.Query().Get("from"); q != "" {
		if d, err := time.ParseInLocation("2006-01-02", q, krat); err == nil {
			from = d
		}
	}
	if q := r.URL.Query().Get("to"); q != "" {
		if d, err := time.ParseInLocation("2006-01-02", q, krat); err == nil {
			to = d
		}
	}

	sum, err := s.d.Analytics.Summarize(r.Context(), from, to)
	if err != nil {
		s.fail(w, "сводка", err)
		return
	}
	s.render(w, "summary", summaryData{
		page:    s.page(r, "Сводка", "summary"),
		S:       sum,
		FromISO: from.Format("2006-01-02"),
		ToISO:   to.Format("2006-01-02"),
	})
}
