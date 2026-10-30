package web

import (
	"net/url"
	"strings"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func fleetURL(view, query string, archived bool) string {
	if view != "drivers" {
		view = "vehicles"
	}
	values := url.Values{"view": {view}}
	if archived {
		values.Set("archive", "1")
	}
	if query != "" {
		values.Set("q", query)
	}
	return "/fleet?" + values.Encode()
}

func filterFleet(vehicles []models.Vehicle, drivers []models.Driver, view, query string, archived bool) fleetData {
	data := fleetData{View: "vehicles", Query: strings.TrimSpace(query), Archived: archived}
	if view == "drivers" {
		data.View = "drivers"
		for _, d := range drivers {
			if !d.Active {
				data.ArchiveCount++
			}
			if d.Active == archived {
				continue
			}
			data.Total++
			if fleetMatches(query, d.Name, d.Phone) {
				data.Drivers = append(data.Drivers, d)
			}
		}
	} else {
		for _, v := range vehicles {
			if !v.Active {
				data.ArchiveCount++
			}
			if v.Active == archived {
				continue
			}
			data.Total++
			if fleetMatches(query, v.Plate, v.Name) {
				data.Vehicles = append(data.Vehicles, v)
			}
		}
	}
	return data
}

func fleetMatches(query string, fields ...string) bool {
	// Убираем разделители, чтобы телефон и госномер находились с пробелами и без.
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			switch r {
			case ' ', '\t', '\n', '+', '-', '(', ')':
				return -1
			}
			return r
		}, strings.ToLower(s))
	}
	query = normalize(query)
	for _, field := range fields {
		if strings.Contains(normalize(field), query) {
			return true
		}
	}
	return false
}
