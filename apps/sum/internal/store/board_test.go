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
							want := expectedGroup(lifecycle, activity, policy, parked, ready, age, now, window)
							if got != want {
								t.Fatalf("bounded %s/%s/%s: got %s want %s", lifecycle, activity, policy, got, want)
							}
						}
					}
				}
			}
		}
	}
}

// expectedGroup is the board rule written as the expected answer, not a call into DeriveGroup.
func expectedGroup(lifecycle, activity, policy string, parked, ready bool, closedAt, now, window int64) string {
	if ready && (lifecycle == "open" || lifecycle == "active") {
		return "waiting"
	}
	if lifecycle == "dropped" {
		return "history"
	}
	if lifecycle == "done" {
		if closedAt > 0 && now >= closedAt && now-closedAt <= window {
			return "done"
		}
		return "history"
	}
	if lifecycle == "active" && activity == "starting" {
		return "queued"
	}
	if lifecycle == "active" && parked {
		return "backlog"
	}
	if lifecycle == "active" {
		return "working"
	}
	if lifecycle == "open" && policy == "on-request" {
		return "backlog"
	}
	if lifecycle == "open" {
		return "queued"
	}
	return "history"
}
