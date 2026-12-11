package app

import "math"

const (
	// DefaultPageSize is used when the caller does not specify a limit.
	DefaultPageSize = 50
	// MaxPageSize caps list endpoints.
	MaxPageSize = 100
)

// ClampHistoryPage bounds explicit HTTP paging before conversion to int32.
// An oversized offset yields an empty page instead of wrapping around.
func ClampHistoryPage(limit, offset int) (int32, int32) {
	return int32(min(max(limit, 1), MaxPageSize)), int32(min(max(offset, 0), math.MaxInt32))
}

// historyServicePage also supports direct callers, for whom a nonpositive
// limit means no limit was specified, rather than an explicit HTTP limit.
func historyServicePage(limit, offset int32) (int32, int32) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	return ClampHistoryPage(int(limit), int(offset))
}
