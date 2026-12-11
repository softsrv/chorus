package app

import (
	"math"
	"testing"
)

func TestHistoryPagePolicy(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limit, offset int32
		httpLimit     int32
		serviceLimit  int32
		wantOffset    int32
	}{
		{"zero", 0, -5, 1, 50, 0},
		{"negative", -5, 2, 1, 50, 2},
		{"minimum", 1, 0, 1, 1, 0},
		{"slice", 7, 11, 7, 7, 11},
		{"maximum", 100, math.MaxInt32, 100, 100, math.MaxInt32},
		{"oversized", 101, 3, 100, 100, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if l, o := ClampHistoryPage(int(tc.limit), int(tc.offset)); l != tc.httpLimit || o != tc.wantOffset {
				t.Errorf("HTTP page = (%d, %d), want (%d, %d)", l, o, tc.httpLimit, tc.wantOffset)
			}
			if l, o := historyServicePage(tc.limit, tc.offset); l != tc.serviceLimit || o != tc.wantOffset {
				t.Errorf("service page = (%d, %d), want (%d, %d)", l, o, tc.serviceLimit, tc.wantOffset)
			}
		})
	}
}
