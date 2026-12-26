package httpapi

import (
	"math"
	"testing"
)

func TestNearbyDistance(t *testing.T) {
	cases := []struct {
		a, b   nearbyCell
		meters float64
	}{
		{nearbyCell{90000, 180000, 100}, nearbyCell{90000, 180000, 100}, 0},
		{nearbyCell{90000, 180000, 100}, nearbyCell{90000, 180001, 100}, 111.2},
		{nearbyCell{127500, 359999, 100}, nearbyCell{127500, 0, 100}, 88.2},
		{nearbyCell{90000, 180000, 100}, nearbyCell{90089, 180000, 100}, 9896.3},
		{nearbyCell{90000, 180000, 100}, nearbyCell{90090, 180000, 100}, 10007.5},
	}
	for _, c := range cases {
		if got := nearbyDistance(c.a, c.b); math.Abs(got-c.meters) > 1 {
			t.Fatalf("distance %.2f, expected %.2f", got, c.meters)
		}
	}
}
