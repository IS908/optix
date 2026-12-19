package intelshared

import (
	"testing"
	"time"
)

func et(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, NY())
}

// 钉死表完整性：2028 的 1/1 落周六且 NYSE 不补休，故整日休市为 9 个。
func TestCalendarCompleteness(t *testing.T) {
	counts := map[int]map[DayRule]int{2026: {}, 2027: {}, 2028: {}}
	for date, entry := range CalendarEntries() {
		d, err := time.Parse("2006-01-02", date)
		if err != nil {
			t.Fatalf("bad calendar key %q", date)
		}
		if entry.Name == "" {
			t.Errorf("%s has no holiday name", date)
		}
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			t.Errorf("%s (%s) falls on a weekend", date, entry.Name)
		}
		counts[d.Year()][entry.Rule]++
	}
	if counts[2026][RuleHoliday] != 10 || counts[2027][RuleHoliday] != 10 || counts[2028][RuleHoliday] != 9 {
		t.Errorf("holidays: 2026=%d 2027=%d 2028=%d, want 10/10/9",
			counts[2026][RuleHoliday], counts[2027][RuleHoliday], counts[2028][RuleHoliday])
	}
	if counts[2026][RuleEarlyClose] != 2 || counts[2027][RuleEarlyClose] != 1 || counts[2028][RuleEarlyClose] != 2 {
		t.Errorf("half days: 2026=%d 2027=%d 2028=%d, want 2/1/2",
			counts[2026][RuleEarlyClose], counts[2027][RuleEarlyClose], counts[2028][RuleEarlyClose])
	}
}

func TestHolidayName(t *testing.T) {
	if got := HolidayName(et(2026, 12, 25, 9, 0)); got != "Christmas Day" {
		t.Errorf("2026-12-25 = %q", got)
	}
	if got := HolidayName(et(2026, 12, 24, 9, 0)); got != "Christmas Eve" {
		t.Errorf("2026-12-24 = %q", got)
	}
	if got := HolidayName(et(2026, 12, 19, 9, 0)); got != "" {
		t.Errorf("a plain Saturday is not an NYSE holiday, got %q", got)
	}
}

func TestSessionClose(t *testing.T) {
	if got := SessionClose(et(2026, 12, 18, 9, 0)); got.Hour() != 16 || got.Minute() != 0 {
		t.Errorf("regular close = %v", got)
	}
	if got := SessionClose(et(2026, 12, 24, 9, 0)); got.Hour() != 13 {
		t.Errorf("early close = %v", got)
	}
}

func TestTradingDayWalks(t *testing.T) {
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	// Thanksgiving 2026 (Thu holiday) + Friday half day + weekend.
	if got := day(NextTradingDay(et(2026, 11, 25, 12, 0))); got != "2026-11-27" {
		t.Errorf("next after Wed before Thanksgiving = %s", got)
	}
	if got := day(PrevTradingDay(et(2026, 11, 27, 12, 0))); got != "2026-11-25" {
		t.Errorf("prev before Black Friday = %s", got)
	}
	// Christmas 2026 falls on Friday: Thu half day → next is Monday 12/28.
	if got := day(NextTradingDay(et(2026, 12, 24, 12, 0))); got != "2026-12-28" {
		t.Errorf("next after Christmas Eve = %s", got)
	}
	if got := day(TradingDaysAhead(et(2026, 12, 18, 22, 0), 5)); got != "2026-12-28" {
		// Mon 21, Tue 22, Wed 23, Thu 24 (half day), Mon 28.
		t.Errorf("5 trading days after 2026-12-18 = %s", got)
	}
}

func TestLastCompletedSession(t *testing.T) {
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	cases := []struct {
		at   time.Time
		want string
	}{
		{et(2026, 12, 18, 15, 59), "2026-12-17"},
		{et(2026, 12, 18, 16, 0), "2026-12-18"},
		{et(2026, 12, 19, 10, 0), "2026-12-18"}, // Saturday
		{et(2026, 12, 21, 8, 0), "2026-12-18"},  // Monday premarket
		{et(2026, 12, 24, 13, 0), "2026-12-24"}, // half day closes at 13:00
		{et(2026, 12, 24, 12, 59), "2026-12-23"},
		{et(2026, 12, 25, 12, 0), "2026-12-24"}, // holiday
	}
	for _, c := range cases {
		if got := day(LastCompletedSession(c.at)); got != c.want {
			t.Errorf("LastCompletedSession(%s) = %s, want %s", c.at.Format(time.RFC3339), got, c.want)
		}
	}
}
