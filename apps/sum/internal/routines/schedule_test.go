package routines

import (
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func testSchedule(timezone string) store.RoutineScheduleSpec {
	return store.RoutineScheduleSpec{Timezone: timezone, Weekdays: []string{}, Hour: 9, Minute: 30}
}

func requireNext(t *testing.T, kind string, spec store.RoutineScheduleSpec, after time.Time, want string) time.Time {
	t.Helper()
	fire, ok, err := NextAfter(kind, spec, after)
	if err != nil || !ok {
		t.Fatalf("NextAfter ok=%v err=%v", ok, err)
	}
	if fire.Format(time.RFC3339) != want {
		t.Fatalf("NextAfter=%s want %s", fire.Format(time.RFC3339), want)
	}
	return fire
}

func TestOnceAndIntervalSchedulesAreDeterministic(t *testing.T) {
	spec := testSchedule("UTC")
	spec.OnceAt = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).UnixMilli()
	requireNext(t, store.RoutineScheduleOnce, spec, time.Date(2026, 1, 2, 9, 59, 59, 999, time.UTC), "2026-01-02T10:00:00Z")
	fire, ok, err := NextAfter(store.RoutineScheduleOnce, spec, time.UnixMilli(spec.OnceAt))
	if err != nil || ok || !fire.IsZero() {
		t.Fatalf("once schedule repeated or errored: %s %v %v", fire, ok, err)
	}

	interval := testSchedule("America/New_York")
	interval.IntervalSeconds = 900
	interval.AnchorAt = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).UnixMilli()
	requireNext(t, store.RoutineScheduleInterval, interval, time.Date(2026, 1, 2, 9, 59, 59, 999, time.UTC), "2026-01-02T10:00:00Z")
	requireNext(t, store.RoutineScheduleInterval, interval, time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC), "2026-01-02T10:15:00Z")
	requireNext(t, store.RoutineScheduleInterval, interval, time.Date(2026, 1, 2, 10, 14, 59, 999, time.UTC), "2026-01-02T10:15:00Z")
}

func TestDailyAndSelectedWeekdays(t *testing.T) {
	daily := testSchedule("America/New_York")
	requireNext(t, store.RoutineScheduleDaily, daily, time.Date(2026, 1, 5, 14, 30, 0, 0, time.UTC), "2026-01-06T14:30:00Z")

	weekdays := testSchedule("America/New_York")
	weekdays.Weekdays = []string{"mon", "wed", "fri"}
	requireNext(t, store.RoutineScheduleWeekdays, weekdays, time.Date(2026, 1, 2, 14, 30, 0, 0, time.UTC), "2026-01-05T14:30:00Z")
	requireNext(t, store.RoutineScheduleWeekdays, weekdays, time.Date(2026, 1, 5, 14, 30, 0, 0, time.UTC), "2026-01-07T14:30:00Z")
}

func TestSpringForwardNonexistentWallTimeFiresAtGapEnd(t *testing.T) {
	spec := testSchedule("America/New_York")
	spec.Hour = 2
	spec.Minute = 30
	after := time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC)
	fire := requireNext(t, store.RoutineScheduleDaily, spec, after, "2024-03-10T07:00:00Z")
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if got := fire.In(location).Format(time.RFC3339); got != "2024-03-10T03:00:00-04:00" {
		t.Fatalf("spring-forward local fire=%s", got)
	}
}

func TestFallBackRepeatedWallTimeFiresOnlyFirstOccurrence(t *testing.T) {
	spec := testSchedule("America/New_York")
	spec.Hour = 1
	spec.Minute = 30
	after := time.Date(2024, 11, 3, 0, 0, 0, 0, time.UTC)
	first := requireNext(t, store.RoutineScheduleDaily, spec, after, "2024-11-03T05:30:00Z")
	requireNext(t, store.RoutineScheduleDaily, spec, first, "2024-11-04T06:30:00Z")
}

func TestPreviewNextBeforeEnablement(t *testing.T) {
	spec := testSchedule("America/New_York")
	spec.Weekdays = []string{"mon", "tue", "wed", "thu", "fri"}
	preview, err := PreviewNext(store.RoutineScheduleWeekdays, spec, time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview) != 3 {
		t.Fatalf("preview length %d", len(preview))
	}
	maximum, err := PreviewNext(store.RoutineScheduleWeekdays, spec, time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC), 32)
	if err != nil || len(maximum) != 32 {
		t.Fatalf("maximum preview length=%d err=%v", len(maximum), err)
	}
	wantUTC := []string{"2026-01-05T14:30:00Z", "2026-01-06T14:30:00Z", "2026-01-07T14:30:00Z"}
	wantWeekdays := []string{"mon", "tue", "wed"}
	for index := range preview {
		if preview[index].UTC != wantUTC[index] || preview[index].Weekday != wantWeekdays[index] || preview[index].Local == "" || preview[index].AtUTC <= 0 {
			t.Fatalf("preview[%d]=%+v", index, preview[index])
		}
	}
}

func TestElapsedAndNextCountsCatchUpAndAdvancesStrictlyFuture(t *testing.T) {
	interval := testSchedule("UTC")
	interval.IntervalSeconds = 60
	interval.AnchorAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	from := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	through := time.Date(2026, 1, 1, 0, 3, 30, 0, time.UTC)
	elapsed, next, hasNext, err := ElapsedAndNext(store.RoutineScheduleInterval, interval, from, through)
	if err != nil || elapsed != 3 || !hasNext || next.Format(time.RFC3339) != "2026-01-01T00:04:00Z" {
		t.Fatalf("elapsed=%d next=%s has=%v err=%v", elapsed, next, hasNext, err)
	}

	daily := testSchedule("UTC")
	from = time.Date(2026, 1, 1, 9, 30, 0, 0, time.UTC)
	through = time.Date(2026, 1, 4, 10, 0, 0, 0, time.UTC)
	elapsed, next, hasNext, err = ElapsedAndNext(store.RoutineScheduleDaily, daily, from, through)
	if err != nil || elapsed != 4 || !hasNext || next.Format(time.RFC3339) != "2026-01-05T09:30:00Z" {
		t.Fatalf("daily elapsed=%d next=%s has=%v err=%v", elapsed, next, hasNext, err)
	}
}

func TestInvalidTimezoneFailsClosed(t *testing.T) {
	spec := testSchedule("not-a-zone")
	if _, err := PreviewNext(store.RoutineScheduleDaily, spec, time.Now(), 1); err == nil {
		t.Fatal("invalid timezone was accepted")
	}
}
