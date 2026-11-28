package daterange

import (
	"fmt"
	"strings"
	"time"
)

// DateLayout 是解析用的固定日期布局（date layout，YYYY-MM-DD）。
const DateLayout = "2006-01-02"

// Range 是闭区间 [From, To]（date range，空边界 = 不限）。
type Range struct {
	From time.Time
	To   time.Time
}

// Parse 解析日期区间（parse date range）：from/to 为 YYYY-MM-DD，空串表示不限；
// To 取该日 23:59:59.999999999；格式非法返回 error。不读取当前时间。
func Parse(from, to string) (Range, error) {
	var r Range
	if s := strings.TrimSpace(from); s != "" {
		t, err := time.Parse(DateLayout, s)
		if err != nil {
			return Range{}, fmt.Errorf("bad from (want YYYY-MM-DD): %q", s)
		}
		r.From = t
	}
	if s := strings.TrimSpace(to); s != "" {
		t, err := time.Parse(DateLayout, s)
		if err != nil {
			return Range{}, fmt.Errorf("bad to (want YYYY-MM-DD): %q", s)
		}
		r.To = t.Add(24*time.Hour - time.Nanosecond)
	}
	return r, nil
}

// Contains 判定时刻是否落在区间内（contains time，含两端；零值边界表示不限）。
func (r Range) Contains(t time.Time) bool {
	if !r.From.IsZero() && t.Before(r.From) {
		return false
	}
	if !r.To.IsZero() && t.After(r.To) {
		return false
	}
	return true
}
