package retrievaleval

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	questionsFile = "questions.jsonl"
	qrelsFile     = "qrels.jsonl"
)

// Question is one search an agent makes. Known-item questions were written
// for a target note by a writer who never saw that note; real questions are
// searches agents actually issued. Reformulations are other phrasings of the
// same need, used only to widen the judging pool.
type Question struct {
	ID             string   `json:"id"`
	Query          string   `json:"query"`
	Stratum        string   `json:"stratum"` // "known-item" or "real"
	Targets        []string `json:"targets,omitempty"`
	Reformulations []string `json:"reformulations,omitempty"`
	Situation      string   `json:"situation,omitempty"`
	Need           string   `json:"need,omitempty"`
	Excluded       string   `json:"excluded,omitempty"` // reason the question is not scored
}

// Qrel is one relevance judgment. Grade 2: the note answers the question or
// is what the agent needs; 1: related and partly useful; 0: not relevant.
// Judge names the pass that produced it; "final" overrides earlier passes.
type Qrel struct {
	QuestionID string `json:"question_id"`
	RecordID   string `json:"record_id"`
	Grade      int    `json:"grade"`
	Judge      string `json:"judge"`
	Reason     string `json:"reason,omitempty"`
}

// Labels holds the resolved grade of every judged (question, note) pair.
type Labels struct {
	grades map[string]map[string]int
}

var judgePrecedence = map[string]int{"final": 3, "adjudicated": 2}

// ResolveLabels keeps, for each pair, the grade from the highest-precedence
// pass: final, then adjudicated, then the primary judge "j1", then any other
// pass in name order. Agreement passes (for example "j2") never override j1.
func ResolveLabels(qrels []Qrel) (*Labels, error) {
	best, err := resolvePicks(qrels)
	if err != nil {
		return nil, err
	}
	l := &Labels{grades: map[string]map[string]int{}}
	for key, p := range best {
		if l.grades[key[0]] == nil {
			l.grades[key[0]] = map[string]int{}
		}
		l.grades[key[0]][key[1]] = p.grade
	}
	return l, nil
}

// winningJudges returns the judge whose grade ResolveLabels keeps for each
// (question, note) pair; invalid labels are skipped.
func winningJudges(qrels []Qrel) map[[2]string]string {
	valid := []Qrel{}
	for _, q := range qrels {
		if q.Grade >= 0 && q.Grade <= 2 && q.QuestionID != "" && q.RecordID != "" && q.Judge != "" {
			valid = append(valid, q)
		}
	}
	best, _ := resolvePicks(valid)
	out := make(map[[2]string]string, len(best))
	for k, p := range best {
		out[k] = p.judge
	}
	return out
}

type labelPick struct {
	rank  int
	judge string
	grade int
}

func resolvePicks(qrels []Qrel) (map[[2]string]labelPick, error) {
	type pick = labelPick
	best := map[[2]string]pick{}
	for _, q := range qrels {
		if q.Grade < 0 || q.Grade > 2 || q.QuestionID == "" || q.RecordID == "" || q.Judge == "" {
			return nil, fmt.Errorf("invalid label %+v", q)
		}
		rank := judgePrecedence[q.Judge]
		if q.Judge == "j1" {
			rank = 1
		}
		key := [2]string{q.QuestionID, q.RecordID}
		old, ok := best[key]
		if !ok || rank > old.rank || (rank == old.rank && rank == 0 && q.Judge < old.judge) {
			best[key] = pick{rank, q.Judge, q.Grade}
		} else if rank == old.rank && q.Judge == old.judge && q.Grade != old.grade {
			return nil, fmt.Errorf("judge %s graded %s/%s twice with different grades", q.Judge, q.QuestionID, q.RecordID)
		}
	}
	return best, nil
}

// Grade returns the grade and whether the pair was judged.
func (l *Labels) Grade(question, record string) (int, bool) {
	g, ok := l.grades[question][record]
	return g, ok
}

// Relevant lists notes at or above minGrade for a question, sorted.
func (l *Labels) Relevant(question string, minGrade int) []string {
	out := []string{}
	for id, g := range l.grades[question] {
		if g >= minGrade {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (l *Labels) Judged(question string) int { return len(l.grades[question]) }

// LoadQuestions reads questions.jsonl and checks identifiers and targets.
func LoadQuestions(dir string, c *Corpus) ([]Question, error) {
	qs, err := readJSONL[Question](filepath.Join(dir, questionsFile))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, q := range qs {
		if q.ID == "" || seen[q.ID] || strings.TrimSpace(q.Query) == "" {
			return nil, fmt.Errorf("question %q is missing an ID or query, or repeats an ID", q.ID)
		}
		seen[q.ID] = true
		if q.Stratum != "known-item" && q.Stratum != "real" {
			return nil, fmt.Errorf("question %s has unknown stratum %q", q.ID, q.Stratum)
		}
		for _, t := range q.Targets {
			if c != nil && c.ByID[t] == nil {
				return nil, fmt.Errorf("question %s targets a note outside the snapshot", q.ID)
			}
		}
	}
	return qs, nil
}

// LoadQrels reads qrels.jsonl, which may be absent before judging.
func LoadQrels(dir string) ([]Qrel, error) {
	path := filepath.Join(dir, qrelsFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}
	return readJSONL[Qrel](path)
}

var identifierPattern = regexp.MustCompile(`"[^"]+"|\b[0-9a-f]{7,64}\b|\b[A-Za-z]+-\d+\b|[\w.-]+/[\w./-]+|\b\w+_\w+\b|\b\w+\.(go|py|rs|md|json|sh|toml|c|h)\b`)

// QueryStyle separates searches that carry an exact identifier (quoted
// phrase, hash, ticket or agent ID, path, snake_case or file name) from
// ordinary wording. Identifier searches favour keyword matching.
func QueryStyle(query string) string {
	if identifierPattern.MatchString(query) {
		return "identifier"
	}
	return "wording"
}
