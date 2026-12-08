package store

import (
	"testing"
	"time"
)

func TestApprovedDisplayGroupsFollowTaskFacts(t *testing.T) {
	now := int64(1_700_000_000_000)
	window := int64(DoneWindow / time.Millisecond)
	cases := []struct {
		lifecycle, activity, policy string
		parked, ready               bool
		closedAt                    int64
		want                        string
	}{
		{"open", "", "on-request", false, true, 0, GroupWaiting},
		{"active", "starting", "when-ready", false, true, 0, GroupWaiting},
		{"dropped", "", "on-request", false, false, now, GroupHistory},
		{"done", "", "on-request", false, false, now, GroupDone},
		{"done", "", "on-request", false, false, now - window - 1, GroupHistory},
		{"active", "starting", "when-ready", false, false, 0, GroupQueued},
		{"active", "running", "when-ready", true, false, 0, GroupBacklog},
		{"active", "running", "when-ready", false, false, 0, GroupWorking},
		{"active", "idle", "on-request", false, false, 0, GroupWorking},
		{"active", "interrupted", "on-request", false, false, 0, GroupWorking},
		{"active", "", "on-request", false, false, 0, GroupWorking},
		{"open", "", "on-request", false, false, 0, GroupBacklog},
		{"open", "", "when-ready", false, false, 0, GroupQueued},
	}
	for _, tc := range cases {
		got := DeriveGroup(tc.lifecycle, tc.activity, tc.policy, tc.parked, tc.ready, tc.closedAt, now)
		if got != tc.want {
			t.Fatalf("%s/%s/%s parked=%v ready=%v: got %s want %s", tc.lifecycle, tc.activity, tc.policy, tc.parked, tc.ready, got, tc.want)
		}
	}
	lifecycles := []string{"open", "active", "done", "dropped"}
	activities := []string{"", "starting", "running", "idle", "interrupted"}
	policies := []string{"on-request", "when-ready"}
	for _, lifecycle := range lifecycles {
		for _, activity := range activities {
			for _, policy := range policies {
				for _, parked := range []bool{false, true} {
					for _, ready := range []bool{false, true} {
						for _, age := range []int64{0, now, now - window - 1} {
							got := DeriveGroup(lifecycle, activity, policy, parked, ready, age, now)
							if !groupInvariant(got, lifecycle, activity, policy, parked, ready, age, now, window) {
								t.Fatalf("bounded %s/%s/%s parked=%v ready=%v age=%d: %s", lifecycle, activity, policy, parked, ready, age, got)
							}
						}
					}
				}
			}
		}
	}
}

// groupInvariant checks each display group as its own boolean fact.
func groupInvariant(got, lifecycle, activity, policy string, parked, ready bool, closedAt, now, window int64) bool {
	openOrActive := lifecycle == "open" || lifecycle == "active"
	recentDone := lifecycle == "done" && closedAt > 0 && now >= closedAt && now-closedAt <= window
	waiting := ready && openOrActive
	history := !waiting && (lifecycle == "dropped" || (lifecycle == "done" && !recentDone) || (!openOrActive && lifecycle != "done"))
	done := !waiting && recentDone
	queued := !waiting && !history && !done && ((lifecycle == "active" && activity == "starting") || (lifecycle == "open" && policy != "on-request"))
	backlog := !waiting && !history && !done && !queued && ((lifecycle == "active" && parked) || (lifecycle == "open" && policy == "on-request"))
	working := !waiting && !history && !done && !queued && !backlog && lifecycle == "active"
	return (got == GroupWaiting) == waiting &&
		(got == GroupHistory) == history &&
		(got == GroupDone) == done &&
		(got == GroupQueued) == queued &&
		(got == GroupBacklog) == backlog &&
		(got == GroupWorking) == working
}
