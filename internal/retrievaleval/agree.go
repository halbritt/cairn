package retrievaleval

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"sort"
)

// Agreement compares two judging passes on the pairs both graded.
type Agreement struct {
	A     string  `json:"a"`
	B     string  `json:"b"`
	Pairs int     `json:"pairs"`
	Exact float64 `json:"exact"`
	Kappa float64 `json:"kappa"`
	// WeightedKappa uses linear weights over grades 0, 1, 2.
	WeightedKappa float64 `json:"weighted_kappa"`
	// RelevantKappa and AnswerKappa treat grade >= 1 and grade 2 as yes.
	RelevantKappa float64   `json:"relevant_kappa"`
	AnswerKappa   float64   `json:"answer_kappa"`
	Confusion     [3][3]int `json:"confusion"`
}

func passGrades(qrels []Qrel, judge string) map[[2]string]int {
	out := map[[2]string]int{}
	for _, q := range qrels {
		if q.Judge == judge {
			out[[2]string{q.QuestionID, q.RecordID}] = q.Grade
		}
	}
	return out
}

func kappa(m [3][3]int, weight func(i, j int) float64) float64 {
	n := 0.0
	rows, cols := [3]float64{}, [3]float64{}
	for i := range 3 {
		for j := range 3 {
			x := float64(m[i][j])
			n += x
			rows[i] += x
			cols[j] += x
		}
	}
	if n == 0 {
		return 0
	}
	observed, expected := 0.0, 0.0
	for i := range 3 {
		for j := range 3 {
			w := weight(i, j)
			observed += w * float64(m[i][j]) / n
			expected += w * rows[i] * cols[j] / (n * n)
		}
	}
	if expected == 1 {
		return 1
	}
	return (observed - expected) / (1 - expected)
}

func binaryKappa(m [3][3]int, yes func(int) bool) float64 {
	var b [3][3]int
	for i := range 3 {
		for j := range 3 {
			bi, bj := 0, 0
			if yes(i) {
				bi = 1
			}
			if yes(j) {
				bj = 1
			}
			b[bi][bj] += m[i][j]
		}
	}
	return kappa(b, func(i, j int) float64 { return boolFloat(i == j) })
}

func boolFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// CompareJudges measures agreement between passes a and b.
func CompareJudges(qrels []Qrel, a, b string) Agreement {
	ga, gb := passGrades(qrels, a), passGrades(qrels, b)
	r := Agreement{A: a, B: b}
	same := 0
	for key, x := range ga {
		if y, ok := gb[key]; ok {
			r.Pairs++
			r.Confusion[x][y]++
			if x == y {
				same++
			}
		}
	}
	if r.Pairs == 0 {
		return r
	}
	r.Exact = float64(same) / float64(r.Pairs)
	r.Kappa = kappa(r.Confusion, func(i, j int) float64 { return boolFloat(i == j) })
	r.WeightedKappa = kappa(r.Confusion, func(i, j int) float64 { return 1 - float64(abs(i-j))/2 })
	r.RelevantKappa = binaryKappa(r.Confusion, func(g int) bool { return g >= 1 })
	r.AnswerKappa = binaryKappa(r.Confusion, func(g int) bool { return g == 2 })
	return r
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func median3(a, b, c int) int {
	s := []int{a, b, c}
	sort.Ints(s)
	return s[1]
}

// runAgree reports agreement between two passes, lists the pairs they
// grade differently for a third pass, and with --resolve records the median
// of the three grades as the adjudicated label.
func runAgree(fs *flag.FlagSet, data *string, rest []string, stdout io.Writer) error {
	a := fs.String("a", "j1", "first judging pass")
	b := fs.String("b", "j2", "second judging pass")
	out := fs.String("disagreements", "", "write the pairs a and b grade differently here (JSONL pairs for packets --pairs)")
	resolve := fs.String("resolve", "", "third pass: record the median of the three grades as 'adjudicated' for each disagreement")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	qrels, err := LoadQrels(*data)
	if err != nil {
		return err
	}
	r := CompareJudges(qrels, *a, *b)
	if r.Pairs == 0 {
		return fmt.Errorf("passes %s and %s share no graded pairs", *a, *b)
	}
	fmt.Fprintf(stdout, "%s vs %s on %d pairs: exact agreement %.3f, kappa %.3f, linear weighted kappa %.3f; relevant (grade>=1) kappa %.3f, answers (grade 2) kappa %.3f\n",
		*a, *b, r.Pairs, r.Exact, r.Kappa, r.WeightedKappa, r.RelevantKappa, r.AnswerKappa)
	fmt.Fprintf(stdout, "confusion (rows %s 0/1/2, columns %s 0/1/2): %v\n", *a, *b, r.Confusion)
	ga, gb := passGrades(qrels, *a), passGrades(qrels, *b)
	differ := [][2]string{}
	for key, x := range ga {
		if y, ok := gb[key]; ok && x != y {
			differ = append(differ, key)
		}
	}
	sort.Slice(differ, func(i, j int) bool {
		return differ[i][0] < differ[j][0] || differ[i][0] == differ[j][0] && differ[i][1] < differ[j][1]
	})
	if *out != "" {
		pairs := make([]packetPair, len(differ))
		for i, k := range differ {
			pairs[i] = packetPair{Question: k[0], Record: k[1]}
		}
		if err := writeJSONL(*out, pairs); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%d disagreements -> %s\n", len(differ), *out)
	}
	if *resolve == "" {
		return nil
	}
	gc := passGrades(qrels, *resolve)
	done := passGrades(qrels, "adjudicated")
	add := []Qrel{}
	missing := 0
	for _, k := range differ {
		c, ok := gc[k]
		if !ok {
			missing++
			continue
		}
		if _, ok := done[k]; ok {
			continue
		}
		add = append(add, Qrel{QuestionID: k[0], RecordID: k[1], Grade: median3(ga[k], gb[k], c), Judge: "adjudicated",
			Reason: fmt.Sprintf("median of %s=%d %s=%d %s=%d", *a, ga[k], *b, gb[k], *resolve, c)})
	}
	if missing > 0 {
		return errors.New(fmt.Sprint(missing, " disagreements have no grade from pass ", *resolve, "; judge them first"))
	}
	all := append(qrels, add...)
	if _, err := ResolveLabels(all); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(*data, qrelsFile), all); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "recorded %d adjudicated labels\n", len(add))
	return nil
}
