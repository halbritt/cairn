package retrievaleval

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
)

// Metric names, all computed at depth 10 (one page of agent results).
const (
	MetricNDCG    = "ndcg@10"
	MetricSuccess = "success@10"
	MetricRecall  = "recall@10"
	MetricMRR     = "mrr@10"
	MetricTarget  = "target@10"
	MetricJudged  = "judged@10"
)

var AllMetrics = []string{MetricNDCG, MetricSuccess, MetricRecall, MetricMRR, MetricTarget, MetricJudged}

// QuestionScores holds one system's metrics on one question. Target is NaN
// for questions without a known-item target.
type QuestionScores map[string]float64

// ScoreRanking computes the metrics for one ranked list. The ranking,
// labels and targets must already be keyed by canonical body (see
// DistinctBodies, Labels.ByBody and canonicalQuestion), so copies of a body
// count once in the ranking and once in the ideal ordering. Grade-2 notes
// count as answers; nDCG uses gains 2^grade-1 against the ideal ordering of
// every judged relevant body. Unjudged notes count as not relevant.
// judged@10 is undefined (NaN) for an empty ranking.
func ScoreRanking(ranked []string, labels *Labels, q Question) QuestionScores {
	const k = 10
	top := ranked[:min(k, len(ranked))]
	answers := labels.Relevant(q.ID, 2)
	isAnswer := map[string]bool{}
	for _, id := range answers {
		isAnswer[id] = true
	}
	s := QuestionScores{}
	dcg, found, judged := 0.0, 0, 0
	first := 0
	for i, id := range top {
		g, ok := labels.Grade(q.ID, id)
		if ok {
			judged++
		}
		dcg += (math.Pow(2, float64(g)) - 1) / math.Log2(float64(i)+2)
		if isAnswer[id] {
			found++
			if first == 0 {
				first = i + 1
			}
		}
	}
	gains := []float64{}
	for _, id := range labels.Relevant(q.ID, 1) {
		g, _ := labels.Grade(q.ID, id)
		gains = append(gains, math.Pow(2, float64(g))-1)
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(gains)))
	ideal := 0.0
	for i, g := range gains[:min(k, len(gains))] {
		ideal += g / math.Log2(float64(i)+2)
	}
	s[MetricNDCG] = 0
	if ideal > 0 {
		s[MetricNDCG] = dcg / ideal
	}
	s[MetricSuccess] = b2f(found > 0)
	s[MetricRecall] = 0
	if len(answers) > 0 {
		s[MetricRecall] = float64(found) / float64(min(len(answers), k))
	}
	s[MetricMRR] = 0
	if first > 0 {
		s[MetricMRR] = 1 / float64(first)
	}
	s[MetricJudged] = math.NaN()
	if len(top) > 0 {
		s[MetricJudged] = float64(judged) / float64(len(top))
	}
	s[MetricTarget] = math.NaN()
	if len(q.Targets) > 0 {
		hit := false
		for _, id := range top {
			for _, t := range q.Targets {
				hit = hit || id == t
			}
		}
		s[MetricTarget] = b2f(hit)
	}
	return s
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Interval is a mean with a 95% percentile bootstrap interval. N is 0 when
// the metric is undefined for every question in the group; the other fields
// are then zero.
type Interval struct {
	Mean float64 `json:"mean"`
	Low  float64 `json:"low"`
	High float64 `json:"high"`
	N    int     `json:"n"`
}

// Bootstrap resamples questions with replacement.
func Bootstrap(values []float64, resamples int, seed uint64) Interval {
	values = finite(values)
	n := len(values)
	if n == 0 {
		return Interval{}
	}
	rng := rand.New(rand.NewPCG(seed, 0x1124))
	means := make([]float64, resamples)
	for r := range means {
		sum := 0.0
		for range n {
			sum += values[rng.IntN(n)]
		}
		means[r] = sum / float64(n)
	}
	sort.Float64s(means)
	return Interval{Mean: mean(values), Low: quantile(means, 0.025), High: quantile(means, 0.975), N: n}
}

// Comparison is the paired difference A minus B over the same questions.
type Comparison struct {
	A          string   `json:"a"`
	B          string   `json:"b"`
	Metric     string   `json:"metric"`
	Difference Interval `json:"difference"`
	PValue     float64  `json:"p_value"`
	// MDE approximates the smallest true difference this set would detect
	// with 80% power at two-sided alpha 0.05: 2.8 x sd / sqrt(n), a normal
	// approximation from the observed paired spread. It is null when fewer
	// than MinChangedForMDE questions differ, where that approximation
	// means nothing (two ties give zero).
	MDE *float64 `json:"minimum_detectable_difference"`
	// EquivalenceInterval is the bootstrap interval after adding
	// EquivalencePseudoPairs questions at +1 and at -1, the largest possible
	// differences. Equivalence needs it, and the plain interval, inside
	// the margin; a few observed questions cannot rule out rare large
	// differences, and this keeps "equivalent" honest when outcomes are
	// sparse.
	EquivalenceInterval Interval `json:"equivalence_interval"`
	Margin              float64  `json:"equivalence_margin"`
	Verdict             string   `json:"verdict"`
	Changed             int      `json:"questions_that_differ"`
	Improved            int      `json:"questions_a_better"`
}

// MinChangedForMDE is the fewest differing questions for which an MDE is
// reported.
const MinChangedForMDE = 10

// MinEquivalenceQuestions is the fewest paired questions for which
// "equivalent" can be the verdict. The padded bootstrap rule was checked
// (false equivalence at most about 4.5% for sparse effects at the margin)
// from 100 to 800 questions at margins 0.03 to 0.2; with fewer questions a
// bootstrap interval of a bounded mean is not trustworthy, and a handful of
// ties with a wide margin gave false verdicts. At the default margin the
// padding alone already needs about 127 identical questions, so the floor
// only matters for wider margins.
const MinEquivalenceQuestions = 100

// MinResamples is the fewest bootstrap and randomization resamples a
// verdict accepts: 1000 leaves 25 resamples in each 2.5% tail of the 95%
// interval.
const MinResamples = 1000

// MaxMargin is the widest equivalence margin accepted; the rule was checked
// up to it.
const MaxMargin = 0.2

// EquivalencePseudoPairs is the number of +1/-1 pseudo-question pairs added
// before the equivalence check. With two pairs, a sparse true difference
// exactly at the margin (a share of questions improving by the full scale)
// is called equivalent at most about 4.5% of the time for 2 to 800
// questions; with none, two ties alone were "equivalent".
const EquivalencePseudoPairs = 2

// Compare runs a paired bootstrap and a paired sign-flip randomization test.
// The sign-flip test assumes questions are independent and, if the setups
// do not differ, that each question's difference is as likely to be
// positive as negative.
func Compare(a, b string, metric string, x, y []float64, resamples int, seed uint64, margin float64) Comparison {
	d := []float64{}
	for i := range x {
		if !math.IsNaN(x[i]) && !math.IsNaN(y[i]) {
			d = append(d, x[i]-y[i])
		}
	}
	c := Comparison{A: a, B: b, Metric: metric, Difference: Bootstrap(d, resamples, seed), Margin: margin}
	for _, v := range d {
		if v != 0 {
			c.Changed++
		}
		if v > 0 {
			c.Improved++
		}
	}
	n := len(d)
	if n < 2 {
		c.Verdict = "too few questions"
		return c
	}
	if resamples < MinResamples {
		c.Verdict = fmt.Sprintf("no verdict: fewer than %d resamples", MinResamples)
		return c
	}
	observed := math.Abs(mean(d))
	rng := rand.New(rand.NewPCG(seed^0x5eed, 0x1124))
	extreme := 0
	for range resamples {
		sum := 0.0
		for _, v := range d {
			if rng.IntN(2) == 0 {
				sum += v
			} else {
				sum -= v
			}
		}
		if math.Abs(sum/float64(n)) >= observed-1e-12 {
			extreme++
		}
	}
	c.PValue = float64(extreme+1) / float64(resamples+1)
	if c.Changed >= MinChangedForMDE {
		mde := 2.8 * stddev(d) / math.Sqrt(float64(n))
		c.MDE = &mde
	}
	padded := append([]float64{}, d...)
	for range EquivalencePseudoPairs {
		padded = append(padded, 1, -1)
	}
	c.EquivalenceInterval = Bootstrap(padded, resamples, seed^0xe9)
	inside := func(i Interval) bool { return i.Low >= -margin && i.High <= margin }
	switch {
	case c.PValue < 0.05 && mean(d) > 0:
		c.Verdict = a + " better"
	case c.PValue < 0.05 && mean(d) < 0:
		c.Verdict = b + " better"
	case n >= MinEquivalenceQuestions && margin > 0 && margin <= MaxMargin && inside(c.Difference) && inside(c.EquivalenceInterval):
		c.Verdict = "equivalent within the margin"
	default:
		c.Verdict = "not separable with this set"
	}
	return c
}

func finite(v []float64) []float64 {
	out := make([]float64, 0, len(v))
	for _, x := range v {
		if !math.IsNaN(x) {
			out = append(out, x)
		}
	}
	return out
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func stddev(v []float64) float64 {
	if len(v) < 2 {
		return 0
	}
	m := mean(v)
	s := 0.0
	for _, x := range v {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(v)-1))
}

func quantile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := min(lo+1, len(sorted)-1)
	return sorted[lo] + (sorted[hi]-sorted[lo])*(pos-float64(lo))
}
