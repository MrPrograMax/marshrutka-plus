package models

import (
	"sort"
	"strings"
)

// SortStops упорядочивает остановки по ручному порядку, затем времени забора,
// районам вдоль трассы и адресу. Время по дорогам этот порядок не рассчитывает.
func SortStops(stops []Booking, direction FlightDirection) {
	rank := map[Region]int{RegionKayerkan: 0, RegionCenter: 1, RegionTalnakh: 2}
	sort.SliceStable(stops, func(i, j int) bool {
		a, b := stops[i], stops[j]
		if a.RoutePosition != b.RoutePosition && (a.RoutePosition > 0 || b.RoutePosition > 0) {
			if a.RoutePosition == 0 {
				return false
			}
			if b.RoutePosition == 0 {
				return true
			}
			return a.RoutePosition < b.RoutePosition
		}
		if direction.ToAirport() && (a.PickupAt == nil) != (b.PickupAt == nil) {
			return a.PickupAt != nil
		}
		if direction.ToAirport() && a.PickupAt != nil && b.PickupAt != nil && !a.PickupAt.Equal(*b.PickupAt) {
			return a.PickupAt.Before(*b.PickupAt)
		}
		if rank[a.Region] != rank[b.Region] {
			if direction.ToAirport() {
				return rank[a.Region] > rank[b.Region]
			}
			return rank[a.Region] < rank[b.Region]
		}
		aa, bb := strings.ToLower(a.DropoffAddr), strings.ToLower(b.DropoffAddr)
		if aa != bb {
			return aa < bb
		}
		return a.ID < b.ID
	})
}
