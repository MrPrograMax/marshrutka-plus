package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
)

func TestSummarySelection(t *testing.T) {
	now := time.Date(2026, 10, 29, 18, 0, 0, 0, krat)
	q := url.Values{"period": {"7d"}, "region": {"talnakh"}, "channel": {"miniapp"}}
	sel, err := parseSummarySelection(q, now)
	if err != nil || sel.From.Format("2006-01-02") != "2026-10-23" || sel.To.Format("2006-01-02") != "2026-10-29" || sel.Filter.Region != "talnakh" {
		t.Fatalf("seven-day filter: %+v, err=%v", sel, err)
	}
	for _, link := range summaryPeriods(sel) {
		if !strings.Contains(link.URL, "region=talnakh") || !strings.Contains(link.URL, "channel=miniapp") {
			t.Fatalf("preset loses filters: %s", link.URL)
		}
	}
	for _, raw := range []string{"from=bad", "from=2026-10-30&to=2026-10-29", "region=unknown", "channel=unknown", "period=unknown"} {
		q, _ := url.ParseQuery(raw)
		if _, err := parseSummarySelection(q, now); err == nil {
			t.Errorf("invalid filter accepted: %s", raw)
		}
	}
}

func TestSummaryCharts(t *testing.T) {
	sum := &analytics.Summary{
		ByDay:  []analytics.DayStat{{Date: time.Date(2026, 10, 28, 0, 0, 0, 0, krat), Total: 6}, {Date: time.Date(2026, 10, 29, 0, 0, 0, 0, krat), Total: 18}},
		ByHour: []analytics.HourStat{{Hour: 7, Total: 4}, {Hour: 10, Total: 8}},
	}
	days, hours := summaryCharts(sum)
	if days[0].Value != 6 || days[0].Percent != 33 || days[1].Percent != 100 || hours[0].Label != "07:00" || hours[0].Percent != 50 {
		t.Fatalf("incorrect chart scale: days=%+v hours=%+v", days, hours)
	}
	days, hours = summaryCharts(&analytics.Summary{})
	if len(days) != 0 || len(hours) != 0 {
		t.Fatal("empty data must not create bars")
	}
}
