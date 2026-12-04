package sim

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// Operations a virtual user can perform. Only scenarios that can be repeated
// forever on the same data are used: reads and idempotent updates. Inserts
// (C*) have a fixed id per iteration and deletes (D*) run out of rows, so
// bookings come from the ticket rush (the contention test) instead.
var opNames = map[string]string{
	"R1": "get reservation",
	"R2": "free seats",
	"R3": "events by city",
	"R4": "order history",
	"R5": "sales report",
	"R6": "top 10 events",
	"J1": "JSON genre+tag",
	"J2": "JSON channel agg",
	"U1": "pay reservation",
	"U4": "update customer",
	"U5": "reschedule event",
}

// OpName is the short English label of a scenario.
func OpName(id string) string {
	if n, ok := opNames[id]; ok {
		return n
	}
	return id
}

// WeightedOp is one entry of a mix.
type WeightedOp struct {
	ID string
	W  int
}

// Mix is the operation mix every virtual user draws from.
type Mix struct {
	Name string
	Desc string
	Ops  []WeightedOp
	sum  int
}

// Mixes lists the available workloads, the default first.
var Mixes = []*Mix{
	{Name: "mixed", Desc: "box office: browsing, seat maps, payments, profile edits", Ops: []WeightedOp{
		{"R2", 20}, {"R3", 20}, {"R1", 15}, {"R4", 12}, {"J1", 10}, {"U1", 10}, {"U4", 7}, {"U5", 5}, {"R5", 1},
	}},
	{Name: "browse", Desc: "read only: fans browsing events and seat maps", Ops: []WeightedOp{
		{"R2", 25}, {"R3", 25}, {"R1", 20}, {"R4", 15}, {"J1", 15},
	}},
	{Name: "write", Desc: "update heavy: payments, profile edits, rescheduling", Ops: []WeightedOp{
		{"U1", 40}, {"U4", 35}, {"U5", 15}, {"R1", 10},
	}},
	{Name: "analytics", Desc: "organizers' reports: aggregations and JSON analytics", Ops: []WeightedOp{
		{"R2", 20}, {"R3", 20}, {"J2", 20}, {"R5", 30}, {"R6", 10},
	}},
}

func init() {
	for _, m := range Mixes {
		for _, o := range m.Ops {
			if _, ok := opNames[o.ID]; !ok {
				panic("mix " + m.Name + " uses unknown op " + o.ID)
			}
			m.sum += o.W
		}
	}
}

// MixByName finds a mix.
func MixByName(name string) (*Mix, error) {
	for _, m := range Mixes {
		if m.Name == strings.ToLower(name) {
			return m, nil
		}
	}
	var names []string
	for _, m := range Mixes {
		names = append(names, m.Name)
	}
	return nil, fmt.Errorf("unknown mix %q (have %s)", name, strings.Join(names, ", "))
}

// nextMix returns the mix after m, wrapping around.
func nextMix(m *Mix) *Mix {
	for i, x := range Mixes {
		if x == m {
			return Mixes[(i+1)%len(Mixes)]
		}
	}
	return Mixes[0]
}

func (m *Mix) pick(r *rand.Rand) string {
	n := r.IntN(m.sum)
	for _, o := range m.Ops {
		if n < o.W {
			return o.ID
		}
		n -= o.W
	}
	return m.Ops[0].ID
}

// Share is the percentage of operations of the given id.
func (m *Mix) Share(id string) float64 {
	for _, o := range m.Ops {
		if o.ID == id {
			return 100 * float64(o.W) / float64(m.sum)
		}
	}
	return 0
}
