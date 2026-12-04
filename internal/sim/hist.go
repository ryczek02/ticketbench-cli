package sim

import "math"

// Latency histogram with geometric buckets: bucket i holds values in
// [histMin*histGrowth^i, histMin*histGrowth^(i+1)). From 1 µs to about 70 s
// in 5 % steps, so every quantile is off by at most 5 %.
const (
	histMin     = 1_000 // 1 µs in ns
	histGrowth  = 1.05
	histBuckets = 372
)

var histLogGrowth = math.Log(histGrowth)

// Hist is a fixed-size latency histogram. The zero value is ready to use.
type Hist struct {
	counts [histBuckets]uint32
	n      uint64
	sum    int64
	max    int64
}

func bucketOf(ns int64) int {
	if ns <= histMin {
		return 0
	}
	i := int(math.Log(float64(ns)/histMin) / histLogGrowth)
	return min(i, histBuckets-1)
}

// bucketMid is the geometric middle of bucket i.
func bucketMid(i int) float64 {
	return histMin * math.Pow(histGrowth, float64(i)+0.5)
}

// Add records one value in nanoseconds.
func (h *Hist) Add(ns int64) {
	if ns < 0 {
		ns = 0
	}
	h.counts[bucketOf(ns)]++
	h.n++
	h.sum += ns
	h.max = max(h.max, ns)
}

// Merge adds every value of o to h.
func (h *Hist) Merge(o *Hist) {
	if o.n == 0 {
		return
	}
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.n += o.n
	h.sum += o.sum
	h.max = max(h.max, o.max)
}

// Count is the number of recorded values.
func (h *Hist) Count() uint64 { return h.n }

// Mean in nanoseconds, 0 when empty.
func (h *Hist) Mean() float64 {
	if h.n == 0 {
		return 0
	}
	return float64(h.sum) / float64(h.n)
}

// Max in nanoseconds.
func (h *Hist) Max() int64 { return h.max }

// Quantile returns the q-quantile (0..1) in nanoseconds, 0 when empty.
func (h *Hist) Quantile(q float64) float64 {
	if h.n == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(h.n)))
	rank = max(rank, 1)
	var seen uint64
	for i, c := range h.counts {
		seen += uint64(c)
		if seen >= rank {
			return min(bucketMid(i), float64(h.max))
		}
	}
	return float64(h.max)
}
