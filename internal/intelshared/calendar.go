package intelshared

import "time"

// DayRule classifies a non-regular NYSE session date.
type DayRule int

const (
	RuleHoliday    DayRule = iota + 1 // 整日休市
	RuleEarlyClose                    // 13:00 ET 提前收盘
)

// CalendarEntry is one NYSE holiday / early-close row.
type CalendarEntry struct {
	Rule DayRule
	Name string
}

// calendarMaxYear：表覆盖上限。超出按「仅周末」降级判定 + CalendarStale 警示。
const calendarMaxYear = 2028

// nyseCalendar：NYSE 2026-2028 假日/半日（手工维护；完整性测试钉条目数）。
// 来源：https://www.nyse.com/trade/hours-calendars（NYSE Holidays & Trading Hours）
// 规则来源：7/4 落周六→前一周五休；落周日→下周一休；圣诞/Juneteenth 同理。
// 半日：感恩节后周五、12/24（当其为交易日时）、7/3（当其为交易日时，即 7/4 落
// 周二至周五）。2028 的 1/1 落周六，NYSE 官方表明确不补休。
//
// 本表原在 internal/intel/calendar.go；#222 下沉到 intelshared，让 postclose
// 等不能反向依赖 intel 的分析平面也能做交易日判定（intel 侧保留薄封装）。
var nyseCalendar = map[string]CalendarEntry{
	// 2026 整日
	"2026-01-01": {RuleHoliday, "New Year's Day"},
	"2026-01-19": {RuleHoliday, "Martin Luther King Jr. Day"},
	"2026-02-16": {RuleHoliday, "Washington's Birthday"},
	"2026-04-03": {RuleHoliday, "Good Friday"},
	"2026-05-25": {RuleHoliday, "Memorial Day"},
	"2026-06-19": {RuleHoliday, "Juneteenth"},
	"2026-07-03": {RuleHoliday, "Independence Day (observed)"},
	"2026-09-07": {RuleHoliday, "Labor Day"},
	"2026-11-26": {RuleHoliday, "Thanksgiving Day"},
	"2026-12-25": {RuleHoliday, "Christmas Day"},
	// 2026 半日
	"2026-11-27": {RuleEarlyClose, "Day after Thanksgiving"},
	"2026-12-24": {RuleEarlyClose, "Christmas Eve"},
	// 2027 整日
	"2027-01-01": {RuleHoliday, "New Year's Day"},
	"2027-01-18": {RuleHoliday, "Martin Luther King Jr. Day"},
	"2027-02-15": {RuleHoliday, "Washington's Birthday"},
	"2027-03-26": {RuleHoliday, "Good Friday"},
	"2027-05-31": {RuleHoliday, "Memorial Day"},
	"2027-06-18": {RuleHoliday, "Juneteenth (observed)"},
	"2027-07-05": {RuleHoliday, "Independence Day (observed)"},
	"2027-09-06": {RuleHoliday, "Labor Day"},
	"2027-11-25": {RuleHoliday, "Thanksgiving Day"},
	"2027-12-24": {RuleHoliday, "Christmas Day (observed)"},
	// 2027 半日
	"2027-11-26": {RuleEarlyClose, "Day after Thanksgiving"},
	// 2028 整日（1/1 周六不补休，故 2028 年内只有 9 个整日休市）
	"2028-01-17": {RuleHoliday, "Martin Luther King Jr. Day"},
	"2028-02-21": {RuleHoliday, "Washington's Birthday"},
	"2028-04-14": {RuleHoliday, "Good Friday"},
	"2028-05-29": {RuleHoliday, "Memorial Day"},
	"2028-06-19": {RuleHoliday, "Juneteenth"},
	"2028-07-04": {RuleHoliday, "Independence Day"},
	"2028-09-04": {RuleHoliday, "Labor Day"},
	"2028-11-23": {RuleHoliday, "Thanksgiving Day"},
	"2028-12-25": {RuleHoliday, "Christmas Day"},
	// 2028 半日
	"2028-07-03": {RuleEarlyClose, "Day before Independence Day"},
	"2028-11-24": {RuleEarlyClose, "Day after Thanksgiving"},
}

// CalendarEntries returns a copy of the NYSE table (tests pin its completeness).
func CalendarEntries() map[string]CalendarEntry {
	out := make(map[string]CalendarEntry, len(nyseCalendar))
	for k, v := range nyseCalendar {
		out[k] = v
	}
	return out
}

func dateKey(t time.Time) string { return t.In(nyLoc).Format("2006-01-02") }

// IsTradingDay reports whether t's America/New_York date has a regular
// (full or early-close) NYSE session.
func IsTradingDay(t time.Time) bool {
	et := t.In(nyLoc)
	if wd := et.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return nyseCalendar[dateKey(et)].Rule != RuleHoliday
}

// EarlyCloseAt：t 当日为半日时返回 (13:00 ET, true)。
func EarlyCloseAt(t time.Time) (time.Time, bool) {
	et := t.In(nyLoc)
	if nyseCalendar[dateKey(et)].Rule != RuleEarlyClose {
		return time.Time{}, false
	}
	return time.Date(et.Year(), et.Month(), et.Day(), 13, 0, 0, 0, nyLoc), true
}

// HolidayName returns the NYSE name for a full-holiday or early-close date,
// "" for ordinary days (weekends included — they are not NYSE holidays).
func HolidayName(t time.Time) string { return nyseCalendar[dateKey(t)].Name }

// CalendarStale：t 超出假日表覆盖年份（届时只剩周末判定，需更新表）。
func CalendarStale(t time.Time) bool { return t.In(nyLoc).Year() > calendarMaxYear }

// SessionClose returns the regular-session close instant on t's ET date:
// 16:00 ET, or 13:00 ET on an early-close day. Callers must check
// IsTradingDay first; on a non-trading day the value is only a wall-clock
// 16:00 with no session behind it.
func SessionClose(t time.Time) time.Time {
	if ec, half := EarlyCloseAt(t); half {
		return ec
	}
	et := t.In(nyLoc)
	return time.Date(et.Year(), et.Month(), et.Day(), 16, 0, 0, 0, nyLoc)
}

// maxCalendarWalk bounds the day-by-day walks below. The longest NYSE closure
// cluster is 4 days, so 14 is unreachable in practice.
const maxCalendarWalk = 14

// NextTradingDay returns midnight ET of the first trading day strictly after
// t's ET date.
func NextTradingDay(t time.Time) time.Time {
	day := etMidnight(t)
	for i := 0; i < maxCalendarWalk; i++ {
		day = day.AddDate(0, 0, 1)
		if IsTradingDay(day) {
			return day
		}
	}
	return day
}

// PrevTradingDay returns midnight ET of the last trading day strictly before
// t's ET date.
func PrevTradingDay(t time.Time) time.Time {
	day := etMidnight(t)
	for i := 0; i < maxCalendarWalk; i++ {
		day = day.AddDate(0, 0, -1)
		if IsTradingDay(day) {
			return day
		}
	}
	return day
}

// LastCompletedSession returns midnight ET of the most recent trading day
// whose regular session has already closed at t: today once t is at/after
// today's close, otherwise the previous trading day.
func LastCompletedSession(t time.Time) time.Time {
	if IsTradingDay(t) && !t.Before(SessionClose(t)) {
		return etMidnight(t)
	}
	return PrevTradingDay(t)
}

// TradingDaysAhead returns midnight ET of the n-th trading day strictly after
// t's ET date (n >= 1).
func TradingDaysAhead(t time.Time, n int) time.Time {
	day := etMidnight(t)
	for i := 0; i < n; i++ {
		day = NextTradingDay(day)
	}
	return day
}

func etMidnight(t time.Time) time.Time {
	et := t.In(nyLoc)
	// Noon anchor then truncate: AddDate on a midnight value is DST-safe in Go
	// (it normalizes wall-clock fields), so plain midnight is fine here.
	return time.Date(et.Year(), et.Month(), et.Day(), 0, 0, 0, 0, nyLoc)
}

// CalendarDTO 是 pulse / postclose JSON 顶层的交易日历状态（#222 P0-3）：让盘后
// 简报在周末/休市日不误报「今日收盘」。所有日期均为 America/New_York 日历日。
type CalendarDTO struct {
	TodayET      string `json:"today_et"`
	IsTradingDay bool   `json:"is_trading_day"`
	IsEarlyClose bool   `json:"is_early_close"`
	// EarlyCloseET：半日的收盘钟点（"13:00"），非半日为 null。
	EarlyCloseET *string `json:"early_close_et"`
	// HolidayName：整日休市或半日的 NYSE 名称；普通交易日与周末为 null。
	HolidayName *string `json:"holiday_name"`
	// LastTradingDay：最近一个「常规时段已收盘」的交易日 —— 当日收盘后即为当日，
	// 盘前/盘中/休市日为上一交易日。postclose 的 regular_close 指的就是这一天。
	LastTradingDay string `json:"last_trading_day"`
	// NextTradingDay：严格晚于 today_et 的下一个交易日。
	NextTradingDay string `json:"next_trading_day"`
	// CalendarStale：today_et 超出内置假日表覆盖年份，只剩周末判定。
	CalendarStale bool `json:"calendar_stale,omitempty"`
}

// CalendarAt 返回 t 时刻的交易日历状态（纯函数）。
func CalendarAt(t time.Time) CalendarDTO {
	const layout = "2006-01-02"
	et := t.In(nyLoc)
	out := CalendarDTO{
		TodayET:        et.Format(layout),
		IsTradingDay:   IsTradingDay(et),
		LastTradingDay: LastCompletedSession(et).Format(layout),
		NextTradingDay: NextTradingDay(et).Format(layout),
		CalendarStale:  CalendarStale(et),
	}
	if ec, half := EarlyCloseAt(et); half {
		out.IsEarlyClose = true
		hhmm := ec.Format("15:04")
		out.EarlyCloseET = &hhmm
	}
	if name := HolidayName(et); name != "" {
		out.HolidayName = &name
	}
	return out
}
