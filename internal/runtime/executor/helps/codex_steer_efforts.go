package helps

// CodexSteerEfforts holds the latest effort-bearing submissions and acceptances.
// The duplex executor protects it with the same lock as its steer bookkeeping.
type CodexSteerEfforts struct {
	entries [codexEffortHistory]codexSteerEffort
	next    uint64
}

type codexSteerEffort struct {
	ticket uint64
	update CodexEffortUpdate
}

// Remember returns a ticket for an effort. A new ticket after acceptance
// orders the effort with the other acceptances, even if they arrive out of order.
func (w *CodexSteerEfforts) Remember(update CodexEffortUpdate) uint64 {
	if !update.HasEffort() {
		return 0
	}
	oldest := 0
	for i, entry := range w.entries {
		if entry.ticket < w.entries[oldest].ticket {
			oldest = i
		}
	}
	w.next++
	w.entries[oldest] = codexSteerEffort{ticket: w.next, update: update}
	return w.next
}

func (w *CodexSteerEfforts) Get(ticket uint64) CodexEffortUpdate {
	for _, entry := range w.entries {
		if entry.ticket == ticket {
			return entry.update
		}
	}
	return CodexEffortUpdate{}
}

func (w *CodexSteerEfforts) Take(ticket uint64) CodexEffortUpdate {
	if ticket != 0 {
		for i, entry := range w.entries {
			if entry.ticket == ticket {
				w.entries[i] = codexSteerEffort{}
				return entry.update
			}
		}
	}
	return CodexEffortUpdate{}
}
