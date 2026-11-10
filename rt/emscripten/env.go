package emscripten

import (
	"fmt"
	"io"
	"math"
	"time"
)

func nothing(*Module, []uint64) (uint64, error) { return 0, nil }

func procExit(_ *Module, a []uint64) (uint64, error) {
	return 0, &ExitError{Code: int32(a[0])}
}

func abort(*Module, []uint64) (uint64, error) {
	return 0, &AbortError{Message: "native code called abort()"}
}

func assertFail(m *Module, a []uint64) (uint64, error) {
	return 0, &AbortError{Message: fmt.Sprintf("assertion failed: %s, at %s:%d in %s",
		m.cstring(uint32(a[0])), m.cstring(uint32(a[1])), int32(a[2]), m.cstring(uint32(a[3])))}
}

func resizeHeap(m *Module, a []uint64) (uint64, error) {
	const pageSize = 1 << 16
	requested := uint64(uint32(a[0]))
	limit := m.heapLimit()
	if requested > limit {
		return 0, nil
	}
	old := uint64(len(m.Memory()))
	// The glue's growth policy: at least 20% more, at most 96MiB over the
	// request, with less overshoot if the first attempts fail.
	for cut := uint64(1); cut <= 4; cut *= 2 {
		grown := min(old+old/(5*cut), requested+96<<20)
		size := min(limit, (max(requested, grown)+pageSize-1)&^(pageSize-1))
		if size < old || m.in.Memory.Grow(uint32((size-old)/pageSize)) >= 0 {
			return 1, nil
		}
	}
	return 0, nil
}

// heapLimit is the most memory the guest may grow to.
func (m *Module) heapLimit() uint64 {
	const pageSize = 1 << 16
	pages := uint64(32768)
	if limits := m.in.Memory.Limits; limits.HasMax {
		pages = min(uint64(limits.Max), 65535)
	}
	return pages * pageSize
}

func heapMax(m *Module, _ []uint64) (uint64, error) { return m.heapLimit(), nil }

func float(v float64) uint64 { return math.Float64bits(v) }

func dateNow(*Module, []uint64) (uint64, error) {
	return float(float64(time.Now().UnixMilli())), nil
}

func getNow(m *Module, _ []uint64) (uint64, error) {
	return float(float64(time.Since(m.start)) / float64(time.Millisecond)), nil
}

func getNowRes(*Module, []uint64) (uint64, error) { return float(1000), nil }

func printTo(stream int) func(*Module, []uint64) (uint64, error) {
	return func(m *Module, a []uint64) (uint64, error) {
		if w := m.files.writer(stream); w != nil {
			io.WriteString(w, m.cstring(uint32(a[0]))+"\n")
		}
		return 0, nil
	}
}

// maxSeconds bounds the times a JavaScript Date can represent.
const maxSeconds = 8_640_000_000_000

// tm field offsets.
const (
	tmSec    = 0
	tmMin    = 4
	tmHour   = 8
	tmMday   = 12
	tmMon    = 16
	tmYear   = 20
	tmWday   = 24
	tmYday   = 28
	tmIsdst  = 32
	tmGmtoff = 36
)

func (m *Module) getTm(ptr uint32, field uint32) int { return int(int32(m.getU32(ptr + field))) }

func (m *Module) setTm(ptr uint32, field uint32, v int) { m.putU32(ptr+field, uint32(int32(v))) }

// offsetWest returns t's offset from UTC in minutes west.
func offsetWest(t time.Time) int {
	_, east := t.Zone()
	return -east / 60
}

// seasonOffsets returns a year's January and July offsets.
func seasonOffsets(year int, loc *time.Location) (winter, summer int) {
	return offsetWest(time.Date(year, 1, 1, 0, 0, 0, 0, loc)), offsetWest(time.Date(year, 7, 1, 0, 0, 0, 0, loc))
}

func zoneName(offset int) string {
	sign := '+'
	if offset >= 0 {
		sign = '-'
	}
	if offset < 0 {
		offset = -offset
	}
	return fmt.Sprintf("UTC%c%02d%02d", sign, offset/60, offset%60)
}

func tzset(m *Module, a []uint64) (uint64, error) {
	loc := m.config.Location
	winter, summer := seasonOffsets(time.Now().In(loc).Year(), loc)
	m.putU32(uint32(a[0]), uint32(int32(max(winter, summer)*60)))
	var daylight uint32
	if winter != summer {
		daylight = 1
	}
	m.putU32(uint32(a[1]), daylight)
	standard, dst := summer, winter
	if summer < winter {
		standard, dst = winter, summer
	}
	m.putString(uint32(a[2]), zoneName(standard), 17)
	m.putString(uint32(a[3]), zoneName(dst), 17)
	return 0, nil
}

func (m *Module) setDate(ptr uint32, t time.Time) {
	m.setTm(ptr, tmSec, t.Second())
	m.setTm(ptr, tmMin, t.Minute())
	m.setTm(ptr, tmHour, t.Hour())
	m.setTm(ptr, tmMday, t.Day())
	m.setTm(ptr, tmMon, int(t.Month())-1)
	m.setTm(ptr, tmYear, t.Year()-1900)
	m.setTm(ptr, tmWday, int(t.Weekday()))
	m.setTm(ptr, tmYday, t.YearDay()-1)
}

func gmtime(m *Module, a []uint64) (uint64, error) {
	seconds := int64(a[0])
	if seconds > maxSeconds || seconds < -maxSeconds {
		return 1, nil
	}
	m.setDate(uint32(a[1]), time.Unix(seconds, 0).UTC())
	return 0, nil
}

func localtime(m *Module, a []uint64) (uint64, error) {
	seconds := int64(a[0])
	if seconds > maxSeconds || seconds < -maxSeconds {
		return 1, nil
	}
	ptr := uint32(a[1])
	t := time.Unix(seconds, 0).In(m.config.Location)
	m.setDate(ptr, t)
	offset := offsetWest(t)
	m.setTm(ptr, tmGmtoff, -offset*60)
	winter, summer := seasonOffsets(t.Year(), m.config.Location)
	isdst := 0
	if summer != winter && offset == min(winter, summer) {
		isdst = 1
	}
	m.setTm(ptr, tmIsdst, isdst)
	return 0, nil
}

func (m *Module) dateFrom(ptr uint32, loc *time.Location) (time.Time, bool) {
	t := time.Date(m.getTm(ptr, tmYear)+1900, time.Month(m.getTm(ptr, tmMon)+1), m.getTm(ptr, tmMday),
		m.getTm(ptr, tmHour), m.getTm(ptr, tmMin), m.getTm(ptr, tmSec), 0, loc)
	seconds := t.Unix()
	return t, seconds <= maxSeconds && seconds >= -maxSeconds
}

func timegm(m *Module, a []uint64) (uint64, error) {
	ptr := uint32(a[0])
	t, ok := m.dateFrom(ptr, time.UTC)
	if !ok {
		return uint64(math.MaxUint64), nil
	}
	m.setTm(ptr, tmWday, int(t.Weekday()))
	m.setTm(ptr, tmYday, t.YearDay()-1)
	return uint64(t.Unix()), nil
}

func mktime(m *Module, a []uint64) (uint64, error) {
	ptr := uint32(a[0])
	loc := m.config.Location
	t, ok := m.dateFrom(ptr, loc)
	if !ok {
		return uint64(math.MaxUint64), nil
	}
	dst := m.getTm(ptr, tmIsdst)
	guessed := offsetWest(t)
	winter, summer := seasonOffsets(t.Year(), loc)
	dstOffset := min(winter, summer)
	if dst < 0 {
		dst = 0
		if summer != winter && dstOffset == guessed {
			dst = 1
		}
	} else if (dst > 0) != (dstOffset == guessed) {
		trueOffset := max(winter, summer)
		if dst > 0 {
			trueOffset = dstOffset
		}
		t = t.Add(time.Duration(trueOffset-guessed) * time.Minute)
		if seconds := t.Unix(); seconds > maxSeconds || seconds < -maxSeconds {
			return uint64(math.MaxUint64), nil
		}
	}
	m.setDate(ptr, t)
	m.setTm(ptr, tmIsdst, dst)
	return uint64(t.Unix()), nil
}
