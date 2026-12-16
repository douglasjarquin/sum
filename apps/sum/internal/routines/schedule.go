// Package routines implements deterministic routine scheduling and execution.
package routines

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const maxScheduleIterations = 1_000_000

func ValidateSchedule(kind string, spec store.RoutineScheduleSpec) error {
	switch kind {
	case store.RoutineScheduleOnce, store.RoutineScheduleInterval, store.RoutineScheduleDaily, store.RoutineScheduleWeekdays:
	case store.RoutineScheduleEvent:
		// Event routines fire from the host-owned polling cadence on their
		// typed trigger, never from a wall-clock schedule.
		if spec.OnceAt != 0 || spec.IntervalSeconds != 0 || spec.Hour != 0 || spec.Minute != 0 || len(spec.Weekdays) != 0 {
			return errors.New("event schedules cannot carry wall-clock timing fields")
		}
		return nil
	default:
		return errors.New("unknown routine schedule kind")
	}
	if spec.Timezone == "" {
		return errors.New("routine schedule requires an explicit IANA timezone")
	}
	if _, err := time.LoadLocation(spec.Timezone); err != nil {
		return errors.New("routine schedule timezone is not a valid IANA location")
	}
	for _, weekday := range spec.Weekdays {
		if weekdayNumber(weekday) < 0 {
			return errors.New("routine weekdays use mon, tue, wed, thu, fri, sat, or sun")
		}
	}
	switch kind {
	case store.RoutineScheduleOnce:
		if spec.OnceAt <= 0 {
			return errors.New("once schedule requires a positive Unix millisecond instant")
		}
	case store.RoutineScheduleInterval:
		if spec.IntervalSeconds <= 0 || spec.IntervalSeconds > 7*24*60*60 {
			return errors.New("interval schedule requires an interval between one second and one week")
		}
	case store.RoutineScheduleDaily, store.RoutineScheduleWeekdays:
		if spec.Hour < 0 || spec.Hour > 23 || spec.Minute < 0 || spec.Minute > 59 {
			return errors.New("daily and weekday schedules require hour 0-23 and minute 0-59")
		}
		if kind == store.RoutineScheduleWeekdays && len(spec.Weekdays) == 0 {
			return errors.New("weekdays schedule requires at least one selected weekday")
		}
	}
	return nil
}

func weekdayNumber(weekday string) int {
	switch weekday {
	case "mon":
		return int(time.Monday)
	case "tue":
		return int(time.Tuesday)
	case "wed":
		return int(time.Wednesday)
	case "thu":
		return int(time.Thursday)
	case "fri":
		return int(time.Friday)
	case "sat":
		return int(time.Saturday)
	case "sun":
		return int(time.Sunday)
	default:
		return -1
	}
}

func NextAfter(kind string, spec store.RoutineScheduleSpec, after time.Time) (time.Time, bool, error) {
	if err := ValidateSchedule(kind, spec); err != nil {
		return time.Time{}, false, err
	}
	after = after.UTC()
	switch kind {
	case store.RoutineScheduleEvent:
		return time.Time{}, false, nil
	case store.RoutineScheduleOnce:
		fire := time.UnixMilli(spec.OnceAt).UTC()
		if fire.After(after) {
			return fire, true, nil
		}
		return time.Time{}, false, nil
	case store.RoutineScheduleInterval:
		intervalMS := spec.IntervalSeconds * 1000
		anchor := spec.AnchorAt
		if anchor < 0 {
			return time.Time{}, false, errors.New("interval anchor cannot be negative")
		}
		afterMS := after.UnixMilli()
		candidate := anchor
		if afterMS >= anchor {
			elapsed := afterMS - anchor
			steps := elapsed/intervalMS + 1
			if steps > (1<<62)/intervalMS {
				return time.Time{}, false, errors.New("interval schedule overflow")
			}
			candidate = anchor + steps*intervalMS
		}
		if candidate < 0 || candidate > (1<<62) {
			return time.Time{}, false, errors.New("interval schedule overflow")
		}
		return time.UnixMilli(candidate).UTC(), true, nil
	case store.RoutineScheduleDaily, store.RoutineScheduleWeekdays:
		location, err := time.LoadLocation(spec.Timezone)
		if err != nil {
			return time.Time{}, false, err
		}
		local := after.In(location)
		year, month, day := local.Date()
		for offset := int64(0); offset < 3700; offset++ {
			date := time.Date(year, month, day+int(offset), 0, 0, 0, 0, location)
			y, m, d := date.Date()
			if kind == store.RoutineScheduleWeekdays && !slices.Contains(spec.Weekdays, weekdayName(date.Weekday())) {
				continue
			}
			fire, fireErr := dailyFire(location, y, m, d, spec.Hour, spec.Minute)
			if fireErr != nil {
				return time.Time{}, false, fireErr
			}
			if fire.After(after) {
				return fire.UTC(), true, nil
			}
		}
		return time.Time{}, false, errors.New("schedule search exceeded ten years")
	default:
		return time.Time{}, false, errors.New("unknown routine schedule kind")
	}
}

func weekdayName(weekday time.Weekday) string {
	switch weekday {
	case time.Monday:
		return "mon"
	case time.Tuesday:
		return "tue"
	case time.Wednesday:
		return "wed"
	case time.Thursday:
		return "thu"
	case time.Friday:
		return "fri"
	case time.Saturday:
		return "sat"
	default:
		return "sun"
	}
}

func wallClockCandidates(location *time.Location, year int, month time.Month, day int, hour, minute int64) ([]time.Time, error) {
	base := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	offsets := map[int]bool{}
	for hourOffset := int64(-72); hourOffset <= 72; hourOffset++ {
		_, offset := base.Add(time.Duration(hourOffset) * time.Hour).In(location).Zone()
		offsets[offset] = true
	}
	targetSeconds := hour*3600 + minute*60
	candidates := make([]time.Time, 0, 2)
	for offset := range offsets {
		candidate := base.Add(time.Duration(targetSeconds-int64(offset)) * time.Second)
		local := candidate.In(location)
		y, m, d := local.Date()
		if y == year && m == month && d == day && int64(local.Hour()) == hour && int64(local.Minute()) == minute && local.Second() == 0 && local.Nanosecond() == 0 {
			candidates = append(candidates, candidate.UTC())
		}
	}
	slices.SortFunc(candidates, time.Time.Compare)
	return slices.Compact(candidates), nil
}

func wallOrdinal(value time.Time, location *time.Location, base time.Time) int64 {
	local := value.In(location)
	y, m, d := local.Date()
	wallAsUTC := time.Date(y, m, d, local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), time.UTC)
	return int64(wallAsUTC.Sub(base) / time.Second)
}

func zoneTransition(location *time.Location, start, end time.Time, oldOffset int) time.Time {
	low := start
	high := end
	for high.Sub(low) > time.Second {
		middle := low.Add(high.Sub(low) / 2)
		_, offset := middle.In(location).Zone()
		if offset == oldOffset {
			low = middle
		} else {
			high = middle
		}
	}
	if high.Nanosecond() != 0 {
		high = high.Truncate(time.Second).Add(time.Second)
	}
	return high.UTC()
}

func gapTransition(location *time.Location, year int, month time.Month, day int, hour, minute int64) (time.Time, bool) {
	base := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	target := hour*3600 + minute*60
	start := base.Add(-72 * time.Hour)
	end := base.Add(72 * time.Hour)
	previousTime := start
	_, previousOffset := start.In(location).Zone()
	for cursor := start.Add(time.Hour); !cursor.After(end); cursor = cursor.Add(time.Hour) {
		_, offset := cursor.In(location).Zone()
		if offset == previousOffset {
			previousTime = cursor
			continue
		}
		transition := zoneTransition(location, previousTime, cursor, previousOffset)
		before := transition.Add(-time.Second)
		beforeWall := wallOrdinal(before, location, base)
		afterWall := wallOrdinal(transition, location, base)
		if beforeWall < afterWall && beforeWall < target && target < afterWall {
			return transition, true
		}
		previousTime = cursor
		previousOffset = offset
	}
	return time.Time{}, false
}

func dailyFire(location *time.Location, year int, month time.Month, day int, hour, minute int64) (time.Time, error) {
	candidates, err := wallClockCandidates(location, year, month, day, hour, minute)
	if err != nil {
		return time.Time{}, err
	}
	if len(candidates) != 0 {
		return candidates[0], nil
	}
	if transition, ok := gapTransition(location, year, month, day, hour, minute); ok {
		return transition, nil
	}
	return time.Time{}, fmt.Errorf("local wall time %02d:%02d does not exist in %s on %04d-%02d-%02d", hour, minute, location, year, month, day)
}

func nextAtOrAfter(kind string, spec store.RoutineScheduleSpec, at time.Time) (time.Time, bool, error) {
	return NextAfter(kind, spec, at.Add(-time.Millisecond))
}

func ElapsedAndNext(kind string, spec store.RoutineScheduleSpec, from, through time.Time) (int64, time.Time, bool, error) {
	if through.Before(from) {
		return 0, time.Time{}, false, errors.New("schedule catch-up range is inverted")
	}
	if err := ValidateSchedule(kind, spec); err != nil {
		return 0, time.Time{}, false, err
	}
	from = from.UTC()
	through = through.UTC()
	var count int64
	if kind == store.RoutineScheduleInterval {
		first, ok, err := nextAtOrAfter(kind, spec, from)
		if err != nil {
			return 0, time.Time{}, false, err
		}
		if ok && !first.After(through) {
			intervalMS := spec.IntervalSeconds * 1000
			count = (through.UnixMilli()-first.UnixMilli())/intervalMS + 1
		}
	} else {
		cursor := from.Add(-time.Millisecond)
		for count < maxScheduleIterations {
			fire, ok, err := NextAfter(kind, spec, cursor)
			if err != nil {
				return 0, time.Time{}, false, err
			}
			if !ok || fire.After(through) {
				break
			}
			count++
			cursor = fire
		}
		if count == maxScheduleIterations {
			return 0, time.Time{}, false, errors.New("schedule catch-up exceeds the bounded iteration limit")
		}
	}
	next, hasNext, err := NextAfter(kind, spec, through)
	if err != nil {
		return 0, time.Time{}, false, err
	}
	return count, next, hasNext, nil
}

func PreviewNext(kind string, spec store.RoutineScheduleSpec, start time.Time, count int) ([]store.RoutineFirePreview, error) {
	preview := make([]store.RoutineFirePreview, 0)
	if count <= 0 || count > 32 {
		return preview, errors.New("routine preview count must be between 1 and 32")
	}
	if err := ValidateSchedule(kind, spec); err != nil {
		return preview, err
	}
	if kind == store.RoutineScheduleEvent {
		return preview, nil
	}
	location, err := time.LoadLocation(spec.Timezone)
	if err != nil {
		return preview, err
	}
	cursor := start.UTC()
	for len(preview) < count {
		fire, ok, nextErr := NextAfter(kind, spec, cursor)
		if nextErr != nil {
			return preview, nextErr
		}
		if !ok {
			break
		}
		local := fire.In(location)
		preview = append(preview, store.RoutineFirePreview{AtUTC: fire.UnixMilli(), UTC: fire.UTC().Format(time.RFC3339), Local: local.Format(time.RFC3339), Weekday: weekdayName(local.Weekday())})
		cursor = fire
	}
	return preview, nil
}
