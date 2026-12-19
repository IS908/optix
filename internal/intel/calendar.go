// Package intel 是 Market Intel 的调度平面：市场时段状态机（M2 纯函数时段
// 轨道；M6 事件抢占、M7 regime 触发将以 DB-backed override 叠加，PhaseAt 兜底）
// 与 /api/intel/* HTTP 契约。零 IBKR、零 LLM。
package intel

import (
	"time"

	"github.com/IS908/optix/internal/intelshared"
)

// nyLoc：America/New_York（二进制已嵌 time/tzdata —— cmd 两个 main 均 import）。
var nyLoc = intelshared.NY()

// NY 返回 America/New_York 时区（CLI 渲染与测试共用）。
func NY() *time.Location { return nyLoc }

// NYSE 假日/半日表自 #222 起下沉到 intelshared（postclose 等平面不能反向依赖
// intel，但同样需要交易日判定）。此处只保留薄封装，时段状态机的调用点不变。

func isTradingDay(t time.Time) bool { return intelshared.IsTradingDay(t) }

// earlyCloseAt：t 当日为半日时返回 (13:00 ET, true)。
func earlyCloseAt(t time.Time) (time.Time, bool) { return intelshared.EarlyCloseAt(t) }

// CalendarStale：t 超出假日表覆盖年份（届时只剩周末判定，需更新表）。
func CalendarStale(t time.Time) bool { return intelshared.CalendarStale(t) }

// CalendarDTO / CalendarAt：交易日历状态（#222 P0-3）。定义在 intelshared，
// 让 postclose 也能在不依赖 intel 的前提下输出同一契约。
type CalendarDTO = intelshared.CalendarDTO

// CalendarAt 返回 t 时刻的交易日历状态（纯函数）。
func CalendarAt(t time.Time) CalendarDTO { return intelshared.CalendarAt(t) }
