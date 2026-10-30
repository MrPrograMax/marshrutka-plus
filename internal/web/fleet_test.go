package web

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestFleetSearch(t *testing.T) {
	vehicles := []models.Vehicle{{ID: 1, Plate: "А001АА24", Name: "Ford Transit", Active: true}, {ID: 2, Plate: "В002ВВ24", Name: "ГАЗель NEXT", Active: true}}
	drivers := []models.Driver{{ID: 3, Name: "Иванов Иван Иванович", Phone: "+70000009001", Active: true}, {ID: 4, Name: "Петров Пётр Петрович", Phone: "+7 (000) 000-90-02", Active: true}}
	for _, tc := range []struct {
		view, query  string
		id           int64
		count, total int
	}{
		{"vehicles", "tRaNsIt", 1, 1, 2}, {"vehicles", "а 001 аа", 1, 1, 2},
		{"vehicles", "гАЗель", 2, 1, 2}, {"vehicles", "Иванов", 0, 0, 2},
		{"drivers", "иВАНов", 3, 1, 2}, {"drivers", "+7 (000) 000-90-01", 3, 1, 2},
		{"drivers", "70000009002", 4, 1, 2}, {"drivers", "Transit", 0, 0, 2},
		{"drivers", "  ", 3, 2, 2}, {"invalid", "Ford", 1, 1, 2},
	} {
		t.Run(tc.view+tc.query, func(t *testing.T) {
			data := filterFleet(vehicles, drivers, tc.view, tc.query, false)
			got := len(data.Vehicles) + len(data.Drivers)
			if got != tc.count || data.Total != tc.total {
				t.Fatalf("got %d/%d, want %d/%d", got, data.Total, tc.count, tc.total)
			}
			var id int64
			if len(data.Vehicles) > 0 {
				id = data.Vehicles[0].ID
			}
			if len(data.Drivers) > 0 {
				id = data.Drivers[0].ID
			}
			if id != tc.id {
				t.Fatalf("wrong match: %d", id)
			}
		})
	}
}

func TestFleetViewsAndSearchState(t *testing.T) {
	server, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"vehicles", "drivers"} {
		query := `<script>alert("test")</script>&+`
		data := filterFleet(nil, nil, view, query, false)
		var out bytes.Buffer
		if err := server.tmpl.ExecuteTemplate(&out, "fleet", data); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		want, unwanted := `action="/vehicles"`, `action="/drivers"`
		if view == "drivers" {
			want, unwanted = unwanted, want
		}
		if !strings.Contains(html, want) || strings.Contains(html, unwanted) {
			t.Fatal("form doesn't match selected view")
		}
		if strings.Contains(html, query) || !strings.Contains(html, "не найдены") {
			t.Fatal("unsafe query or missing empty state")
		}
		destination, err := url.Parse(fleetURL(view, query, false))
		if err != nil {
			t.Fatal(err)
		}
		if destination.Path != "/fleet" || destination.Query().Get("view") != view || destination.Query().Get("q") != query {
			t.Fatal("redirect lost fleet search state")
		}
	}
}

func TestFleetArchiveSeparation(t *testing.T) {
	vehicles := []models.Vehicle{{ID: 1, Plate: "Active", Active: true}, {ID: 2, Plate: "Archived", Active: false}}
	drivers := []models.Driver{{ID: 3, Name: "Active", Active: true}, {ID: 4, Name: "Archived", Active: false}}
	for _, view := range []string{"vehicles", "drivers"} {
		for _, archive := range []bool{false, true} {
			data := filterFleet(vehicles, drivers, view, "", archive)
			if data.Total != 1 || data.ArchiveCount != 1 {
				t.Fatal("incorrect counts for active/archive")
			}
			if view == "drivers" && (len(data.Drivers) != 1 || data.Drivers[0].Active == archive) {
				t.Fatal("driver in wrong list")
			}
			if view == "vehicles" && (len(data.Vehicles) != 1 || data.Vehicles[0].Active == archive) {
				t.Fatal("vehicle in wrong list")
			}
			inverseQuery := "Archived"
			if archive {
				inverseQuery = "Active"
			}
			empty := filterFleet(vehicles, drivers, view, inverseQuery, archive)
			if len(empty.Vehicles)+len(empty.Drivers) != 0 {
				t.Fatal("search crossed archive boundary")
			}
			destination, _ := url.Parse(fleetURL(view, "search", archive))
			if (destination.Query().Get("archive") == "1") != archive {
				t.Fatal("lost archive navigation")
			}
		}
	}
}
