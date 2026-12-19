package intel

import (
	"testing"
	"time"
)

func dET(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, NY())
}

func TestIsTradingDay(t *testing.T) {
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"normal weekday", dET(2026, 6, 12, 12, 0), true},
		{"saturday", dET(2026, 6, 13, 12, 0), false},
		{"sunday", dET(2026, 6, 14, 12, 0), false},
		{"july4 observed fri", dET(2026, 7, 3, 12, 0), false},
		{"good friday 2026", dET(2026, 4, 3, 12, 0), false},
		{"thanksgiving 2026", dET(2026, 11, 26, 12, 0), false},
		{"half day is trading day", dET(2026, 11, 27, 12, 0), true},
		{"juneteenth 2027 observed", dET(2027, 6, 18, 12, 0), false},
		{"christmas 2027 observed fri", dET(2027, 12, 24, 12, 0), false},
		{"new year 2028 not observed", dET(2028, 1, 3, 12, 0), true},
		{"independence day 2028", dET(2028, 7, 4, 12, 0), false},
		{"thanksgiving 2028", dET(2028, 11, 23, 12, 0), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isTradingDay(c.t); got != c.want {
				t.Errorf("isTradingDay(%s) = %v, want %v", c.t, got, c.want)
			}
		})
	}
}

func TestEarlyClose(t *testing.T) {
	if ec, half := earlyCloseAt(dET(2026, 11, 27, 9, 0)); !half || ec.Hour() != 13 {
		t.Errorf("2026-11-27 should be 13:00 early close, got %v %v", ec, half)
	}
	if _, half := earlyCloseAt(dET(2026, 6, 12, 9, 0)); half {
		t.Error("normal day must not be early close")
	}
	// 2027-12-23：12/24 已是观察假日，前一天是全天
	if _, half := earlyCloseAt(dET(2027, 12, 23, 9, 0)); half {
		t.Error("2027-12-23 is a FULL day (12-24 observed holiday)")
	}
	if ec, half := earlyCloseAt(dET(2028, 7, 3, 9, 0)); !half || ec.Hour() != 13 {
		t.Errorf("2028-07-03 should be 13:00 early close, got %v %v", ec, half)
	}
	if ec, half := earlyCloseAt(dET(2028, 11, 24, 9, 0)); !half || ec.Hour() != 13 {
		t.Errorf("2028-11-24 should be 13:00 early close, got %v %v", ec, half)
	}
}

// 表完整性测试随表下沉到 intelshared（calendar_test.go）。此处钉 CalendarAt 的
// 语义：周末/假日不是交易日、last_trading_day 指最近已收盘的常规时段。
func TestCalendarAt(t *testing.T) {
	cases := []struct {
		name                    string
		at                      time.Time
		today                   string
		trading, early          bool
		earlyClose, holiday     string
		lastTrading, nextTradng string
	}{
		{"friday after close", dET(2026, 12, 18, 22, 30), "2026-12-18", true, false, "", "", "2026-12-18", "2026-12-21"},
		{"friday intraday", dET(2026, 12, 18, 11, 0), "2026-12-18", true, false, "", "", "2026-12-17", "2026-12-21"},
		{"friday at the close bell", dET(2026, 12, 18, 16, 0), "2026-12-18", true, false, "", "", "2026-12-18", "2026-12-21"},
		{"saturday", dET(2026, 12, 19, 9, 0), "2026-12-19", false, false, "", "", "2026-12-18", "2026-12-21"},
		{"christmas eve half day before 13:00", dET(2026, 12, 24, 12, 59), "2026-12-24", true, true, "13:00", "Christmas Eve", "2026-12-23", "2026-12-28"},
		{"christmas eve half day after 13:00", dET(2026, 12, 24, 13, 0), "2026-12-24", true, true, "13:00", "Christmas Eve", "2026-12-24", "2026-12-28"},
		{"christmas day holiday", dET(2026, 12, 25, 10, 0), "2026-12-25", false, false, "", "Christmas Day", "2026-12-24", "2026-12-28"},
		{"thanksgiving", dET(2026, 11, 26, 10, 0), "2026-11-26", false, false, "", "Thanksgiving Day", "2026-11-25", "2026-11-27"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CalendarAt(c.at)
			if got.TodayET != c.today || got.IsTradingDay != c.trading || got.IsEarlyClose != c.early {
				t.Fatalf("today/trading/early = %s/%v/%v, want %s/%v/%v", got.TodayET, got.IsTradingDay, got.IsEarlyClose, c.today, c.trading, c.early)
			}
			if deref(got.EarlyCloseET) != c.earlyClose || deref(got.HolidayName) != c.holiday {
				t.Fatalf("early_close_et/holiday = %q/%q, want %q/%q", deref(got.EarlyCloseET), deref(got.HolidayName), c.earlyClose, c.holiday)
			}
			if (got.EarlyCloseET == nil) != (c.earlyClose == "") || (got.HolidayName == nil) != (c.holiday == "") {
				t.Fatalf("nil-ness mismatch: %+v", got)
			}
			if got.LastTradingDay != c.lastTrading || got.NextTradingDay != c.nextTradng {
				t.Fatalf("last/next = %s/%s, want %s/%s", got.LastTradingDay, got.NextTradingDay, c.lastTrading, c.nextTradng)
			}
		})
	}
}

// UTC 输入必须按 ET 日历日判定：周六 02:00 UTC 仍是周五晚上的 ET。
func TestCalendarAtUsesETDate(t *testing.T) {
	got := CalendarAt(time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC))
	if got.TodayET != "2026-12-18" || !got.IsTradingDay || got.LastTradingDay != "2026-12-18" {
		t.Fatalf("got %+v", got)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestCalendarStale(t *testing.T) {
	if CalendarStale(dET(2027, 12, 31, 12, 0)) {
		t.Error("2027 covered → not stale")
	}
	if CalendarStale(dET(2028, 12, 29, 12, 0)) {
		t.Error("2028 covered → not stale")
	}
	if !CalendarStale(dET(2029, 1, 2, 12, 0)) {
		t.Error("2029 beyond table → stale")
	}
	// 表滚出后按「仅周末」降级判定；2029-01-01 真实假日会被视为交易日。
	if !isTradingDay(dET(2029, 1, 1, 12, 0)) {
		t.Error("2029 beyond table must degrade to weekend-only judgment")
	}
}
