package models

import (
	"reflect"
	"testing"
	"time"
)

func TestSortStops(t *testing.T) {
	early, late := time.Now(), time.Now().Add(time.Hour)
	stops := []Booking{
		{ID: 1, Region: RegionKayerkan, DropoffAddr: "Б"},
		{ID: 2, Region: RegionCenter, DropoffAddr: "А"},
		{ID: 3, Region: RegionTalnakh, DropoffAddr: "В"},
		{ID: 4, Region: RegionCenter, DropoffAddr: "В", PickupAt: &late},
		{ID: 5, Region: RegionKayerkan, DropoffAddr: "А", PickupAt: &early},
	}
	for _, tc := range []struct {
		direction FlightDirection
		want      []int64
	}{
		{Arrival, []int64{5, 1, 2, 4, 3}},
		{Departure, []int64{5, 4, 3, 2, 1}},
	} {
		copy := append([]Booking(nil), stops...)
		SortStops(copy, tc.direction)
		var ids []int64
		for _, b := range copy {
			ids = append(ids, b.ID)
		}
		if !reflect.DeepEqual(ids, tc.want) {
			t.Fatalf("%s: %v", tc.direction, ids)
		}
	}
	stops[0].RoutePosition = 1
	SortStops(stops, Departure)
	if stops[0].ID != 1 {
		t.Fatal("manual order was ignored")
	}
}
