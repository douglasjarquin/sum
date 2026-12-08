package store

import "time"

const (
	GroupWaiting = "waiting"
	GroupBacklog = "backlog"
	GroupQueued  = "queued"
	GroupWorking = "working"
	GroupDone    = "done"
	GroupHistory = "history"
)

// DoneWindow is the recent Done view. Older done work is history.
const DoneWindow = 7 * 24 * time.Hour

// A ready decision outranks starting and parking: Waiting on you is not a start policy.
// Holds and unmet dependencies do not change the group.
func DeriveGroup(lifecycle, activity, policy string, parked, ready bool, closedAt, now int64) string {
	if ready && (lifecycle == "open" || lifecycle == "active") {
		return GroupWaiting
	}
	switch lifecycle {
	case "dropped":
		return GroupHistory
	case "done":
		window := int64(DoneWindow / time.Millisecond)
		if closedAt > 0 && now >= closedAt && now-closedAt <= window {
			return GroupDone
		}
		return GroupHistory
	case "active":
		if activity == "starting" {
			return GroupQueued
		}
		if parked {
			return GroupBacklog
		}
		return GroupWorking
	case "open":
		if policy == "on-request" {
			return GroupBacklog
		}
		return GroupQueued
	default:
		return GroupHistory
	}
}
