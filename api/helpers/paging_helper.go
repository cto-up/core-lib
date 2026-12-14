package helpers

import (
	"math"

	sqlservice "github.com/cto-up/core-lib/pkg/shared/sql"
)

type PagingRequest struct {
	Page            *int32 `form:"page" binding:"required,min=1"`
	PageSize        *int32 `form:"page_size" binding:"required,min=1,max=50"`
	SortBy          *string
	Order           *string
	MaxPageSize     int32
	DefaultPage     int32
	DefaultPageSize int32
	DefaultSortBy   string
	DefaultOrder    string
}

func GetPagingSQL(pagingRequest PagingRequest) sqlservice.PagingSQL {

	pageSize := pagingRequest.DefaultPageSize
	if pagingRequest.PageSize != nil && *pagingRequest.PageSize > 0 {
		pageSize = min(*pagingRequest.PageSize, pagingRequest.MaxPageSize)
	}

	// Calculate offset based on page number
	offset := int32(0)
	if pagingRequest.Page != nil && *pagingRequest.Page > 1 {
		offset = int32(min(int64(pageSize)*int64(*pagingRequest.Page-1), math.MaxInt32))
	}

	sortBy := pagingRequest.DefaultSortBy
	if pagingRequest.SortBy != nil && *pagingRequest.SortBy != "" {
		sortBy = *pagingRequest.SortBy
	}

	order := "asc"
	if pagingRequest.Order != nil && *pagingRequest.Order != "asc" {
		order = "desc"
	}

	return sqlservice.PagingSQL{
		Offset:   offset,
		PageSize: pageSize,
		SortBy:   sortBy,
		Order:    order,
	}
}
