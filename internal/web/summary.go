package web

import (
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
)

type summaryData struct {
	page
	S         *analytics.Summary
	FromISO   string
	ToISO     string
	Filter    analytics.Filter
	Error     string
	Periods   []summaryPeriod
	DayChart  []summaryBar
	HourChart []summaryBar
}

type summaryPeriod struct {
	Label, URL string
	Active     bool
}
type summaryBar struct {
	Label          string
	Value, Percent int
}
type summarySelection struct {
	From, To time.Time
	Filter   analytics.Filter
	Period   string
}

func parseSummarySelection(q url.Values, now time.Time) (summarySelection, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, krat)
	sel := summarySelection{From: today.AddDate(0, 0, -29), To: today,
		Filter: analytics.Filter{Direction: q.Get("direction"), Region: q.Get("region"), Channel: q.Get("channel")}, Period: q.Get("period")}
	switch sel.Period {
	case "today":
		sel.From = today
	case "7d":
		sel.From = today.AddDate(0, 0, -6)
	case "", "30d":
	default:
		return sel, fmt.Errorf("Неизвестный период.")
	}
	for key, dest := range map[string]*time.Time{"from": &sel.From, "to": &sel.To} {
		if raw := q.Get(key); raw != "" {
			date, err := time.ParseInLocation("2006-01-02", raw, krat)
			if err != nil {
				return sel, fmt.Errorf("Проверь даты периода.")
			}
			*dest = date
			sel.Period = ""
		}
	}
	if sel.From.After(sel.To) {
		return sel, fmt.Errorf("Дата «С» должна быть не позже даты «По».")
	}
	if err := sel.Filter.Validate(); err != nil {
		return sel, err
	}
	if q.Get("from") == "" && q.Get("to") == "" && sel.Period == "" {
		sel.Period = "30d"
	}
	return sel, nil
}

func summaryPeriods(sel summarySelection) []summaryPeriod {
	var links []summaryPeriod
	for _, option := range []struct{ key, label string }{{"today", "Сегодня"}, {"7d", "7 дней"}, {"30d", "30 дней"}} {
		q := url.Values{"period": {option.key}}
		if sel.Filter.Direction != "" {
			q.Set("direction", sel.Filter.Direction)
		}
		if sel.Filter.Region != "" {
			q.Set("region", sel.Filter.Region)
		}
		if sel.Filter.Channel != "" {
			q.Set("channel", sel.Filter.Channel)
		}
		links = append(links, summaryPeriod{Label: option.label, URL: "/summary?" + q.Encode(), Active: sel.Period == option.key})
	}
	return links
}

func summaryCharts(sum *analytics.Summary) ([]summaryBar, []summaryBar) {
	days, hours := []summaryBar{}, []summaryBar{}
	for _, day := range sum.ByDay {
		days = append(days, summaryBar{Label: day.Date.Format("02.01"), Value: day.Total})
	}
	for _, hour := range sum.ByHour {
		hours = append(hours, summaryBar{Label: fmt.Sprintf("%02d:00", hour.Hour), Value: hour.Total})
	}
	for _, bars := range [][]summaryBar{days, hours} {
		peak := 0
		for _, bar := range bars {
			if bar.Value > peak {
				peak = bar.Value
			}
		}
		if peak == 0 {
			continue
		}
		for i := range bars {
			bars[i].Percent = bars[i].Value * 100 / peak
		}
	}
	return days, hours
}

// summary — сводка владельца за период (по умолчанию последние 30 дней).
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	sel, err := parseSummarySelection(r.URL.Query(), time.Now().In(krat))
	data := summaryData{page: s.page(r, "Сводка", "summary"), FromISO: sel.From.Format("2006-01-02"), ToISO: sel.To.Format("2006-01-02"),
		Filter: sel.Filter, Periods: summaryPeriods(sel), S: &analytics.Summary{From: sel.From, To: sel.To}}
	if err != nil {
		data.Error = err.Error()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "summary", data)
		return
	}
	sum, err := s.d.Analytics.SummarizeFiltered(r.Context(), sel.From, sel.To, sel.Filter)
	if err != nil {
		s.fail(w, "сводка", err)
		return
	}
	data.S = sum
	data.DayChart, data.HourChart = summaryCharts(sum)
	s.render(w, "summary", data)
}
