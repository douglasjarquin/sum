package admission

import "testing"

// One coordination directory counts a live or uncertain reservation and one writer for every origin.
// A different directory does not. Elapsed time is not an event and cannot release either.
func TestSharedAdmissionEveryShortSequence(t *testing.T) {
	events := []string{"N", "A", "U", "S", "O", "R", "F", "W"}
	var sequences [][]string
	sequences = append(sequences, []string{})
	for _, first := range events {
		sequences = append(sequences, []string{first})
		for _, second := range events {
			sequences = append(sequences, []string{first, second})
			for _, third := range events {
				sequences = append(sequences, []string{first, second, third})
			}
		}
	}
	if len(sequences) != 1+8+64+512 {
		t.Fatalf("bound %d", len(sequences))
	}
	for _, sequence := range sequences {
		state := ""
		writer := false
		for i, event := range sequence {
			receipts := receiptsFor(state)
			var err error
			switch event {
			case "N", "A":
				err = MayReserve(receipts, "ns-1", "task-1", "checkout-1", writer)
			case "O":
				err = MayReserve(receipts, "ns-2", "task-1", "checkout-1", false)
			case "F":
				err = MayFallback(receipts, "ns-1", "task-1", "checkout-1", writer)
			}
			want := predict(state, writer, event)
			if (err != nil) != (want == "refuse") {
				t.Fatalf("%v at %s state %q writer %v err %v", sequence[:i+1], event, state, writer, err)
			}
			state, writer = step(state, writer, event, err)
		}
		restarted := Blocks(receiptsFor(state), "ns-1", "task-1", "checkout-1")
		if restarted != (state == Reserved || state == Uncertain) {
			t.Fatalf("%v restart cleared %s", sequence, state)
		}
	}
}

func predict(state string, writer bool, event string) string {
	holding := state == Reserved || state == Uncertain
	switch event {
	case "N", "A", "F":
		if holding || writer {
			return "refuse"
		}
	}
	return "allow"
}

func step(state string, writer bool, event string, err error) (string, bool) {
	if err != nil {
		return state, writer
	}
	switch event {
	case "N", "A":
		return Reserved, writer
	case "U":
		if state == Reserved || state == Uncertain {
			return Uncertain, writer
		}
	case "S":
		return Settled, writer
	case "W":
		return state, true
	}
	return state, writer
}

func receiptsFor(state string) []Receipt {
	if state != Reserved && state != Uncertain && state != Active {
		return nil
	}
	return []Receipt{{Namespace: "ns-1", Origin: "native", TaskKey: "task-1", Checkout: "checkout-1", ID: "rsv-1", State: state}}
}
