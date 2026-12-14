package helpers

import "testing"

// office#830
func TestAPageIsAlwaysOneTheDatabaseTakes(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	for name, tc := range map[string]struct {
		page, size           *int32
		wantSize, wantOffset int32
	}{
		"nothing asked":     {nil, nil, 10, 0},
		"size 0":            {nil, n(0), 10, 0},
		"size -1":           {nil, n(-1), 10, 0},
		"size at the limit": {n(2), n(50), 50, 50},
		"size over it":      {n(2), n(51), 50, 50},
		"page 0":            {n(0), n(20), 20, 0},
		"a huge page":       {n(2147483647), n(50), 50, 2147483647},
	} {
		got := GetPagingSQL(PagingRequest{Page: tc.page, PageSize: tc.size, MaxPageSize: 50, DefaultPageSize: 10})
		if got.PageSize != tc.wantSize || got.Offset != tc.wantOffset {
			t.Errorf("%s = size %d, offset %d; want %d, %d", name, got.PageSize, got.Offset, tc.wantSize, tc.wantOffset)
		}
	}
}
