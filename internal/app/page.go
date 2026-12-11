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
	var pageLimit, pageOffset int32
	if limit > MaxPageSize {
		pageLimit = MaxPageSize
	} else if limit < 1 {
		pageLimit = 1
	} else {
		pageLimit = int32(limit)
	}
	if offset > math.MaxInt32 {
		pageOffset = math.MaxInt32
	} else if offset < 0 {
		pageOffset = 0
	} else {
		pageOffset = int32(offset)
	}
	return pageLimit, pageOffset
}

// historyServicePage also supports direct callers, for whom a nonpositive
// limit means no limit was specified, rather than an explicit HTTP limit.
func historyServicePage(limit, offset int32) (int32, int32) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	return ClampHistoryPage(int(limit), int(offset))
}
