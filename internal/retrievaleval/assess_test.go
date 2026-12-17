package retrievaleval

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestFakeJudgeProcess is not a test: assess tests run this test binary as
// a judge command. It grades a candidate 2 when its note holds the word
// ANSWER and 0 otherwise, unless RETRIEVALEVAL_FAKE_JUDGE asks it to
// misbehave.
func TestFakeJudgeProcess(t *testing.T) {
	mode := os.Getenv("RETRIEVALEVAL_FAKE_JUDGE")
	if mode == "" {
		return
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") || strings.HasPrefix(kv, "CAIRN_") {
			fmt.Fprintln(os.Stderr, "judge saw", strings.SplitN(kv, "=", 2)[0])
			os.Exit(3)
		}
	}
	if counter := os.Getenv("RETRIEVALEVAL_FAKE_JUDGE_COUNT"); counter != "" {
		b, _ := os.ReadFile(counter)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		os.WriteFile(counter, []byte(strconv.Itoa(n+1)), 0o600)
		if limit, err := strconv.Atoi(os.Getenv("RETRIEVALEVAL_FAKE_JUDGE_LIMIT")); err == nil && n >= limit {
			mode = "quota"
		}
	}
	if mode == "quota" {
		fmt.Fprintln(os.Stderr, "You've hit your usage limit. Try again at 5pm.")
		os.Exit(1)
	}
	in, _ := io.ReadAll(os.Stdin)
	question, label := "", ""
	var note strings.Builder
	inNote := false
	emit := func() {
		if label == "" {
			return
		}
		g := 0
		if strings.Contains(note.String(), "ANSWER") || mode == "lenient" {
			g = 2
		}
		line, _ := json.Marshal(map[string]any{"q": question, "id": label, "grade": g, "why": "fake"})
		fmt.Println(string(line))
		label = ""
		note.Reset()
	}
	fmt.Println("```jsonl")
	sc := bufio.NewScanner(strings.NewReader(string(in)))
	sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "## Question "):
			emit()
			question = strings.TrimPrefix(line, "## Question ")
		case strings.HasPrefix(line, "### Candidate "):
			emit()
			label = strings.Fields(strings.TrimPrefix(line, "### Candidate "))[0]
		case line == "<note>":
			inNote = true
		case line == "</note>":
			inNote = false
		case inNote:
			note.WriteString(line + "\n")
		}
	}
	emit()
	fmt.Println("```")
	os.Exit(0)
}

// assessFixture: 20 questions. Each has ten judged notes (one answer) and
// one unjudged note that also answers it. The baseline's dense ranking
// puts the judged answer first; the candidate's also brings up the
// unjudged answer, which assess must have judged.
func assessFixture(t *testing.T) string {
	t.Helper()
	bodies := map[string]string{}
	questions := []Question{}
	qrels := []Qrel{}
	for q := range 20 {
		qid := fmt.Sprintf("q%02d", q)
		questions = append(questions, Question{ID: qid, Query: fmt.Sprintf("kaq%02d kbq%02d", q, q), Stratum: "real"})
		for i := range 10 {
			id := fmt.Sprintf("n%02d-%d", q, i)
			text := "other matter"
			grade := 0
			if i == 0 {
				text, grade = "ANSWER here", 2
			}
			bodies[id] = fmt.Sprintf("kaq%02d %s %d", q, text, i)
			qrels = append(qrels, Qrel{QuestionID: qid, RecordID: id, Grade: grade, Judge: "j1"})
		}
		bodies[fmt.Sprintf("u%02d", q)] = fmt.Sprintf("kbq%02d also an ANSWER", q)
	}
	data := writeTestData(t, bodies, questions, qrels)
	c, err := LoadCorpus(filepath.Join(data, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	// One direction per question plus a shared one: a question's own notes
	// are close to it, other questions' notes are orthogonal.
	unit := func(q int, shared float32) []float32 {
		v := make([]float32, 21)
		if q >= 0 {
			v[q] = 1
		}
		v[20] = shared
		return normalized(v)
	}
	for _, label := range []string{"base", "cand"} {
		v := &VectorSet{Schema: VectorSchema, System: label, SnapshotID: c.Meta.ID, Dimensions: 21, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{},
			Identity: map[string]string{"kind": "worker", "model_sha256": label, "verified_notes": "3"}}
		for q := range 20 {
			v.Queries[questions[q].Query] = unit(q, 0)
		}
		for _, n := range c.Notes {
			var q int
			fmt.Sscanf(n.RecordID[1:3], "%d", &q)
			vec := unit(q, 2)
			switch {
			case strings.HasSuffix(n.RecordID, "-0"):
				vec = unit(q, 0)
			case strings.HasPrefix(n.RecordID, "u") && label == "cand":
				vec = unit(q, 0.01)
			case strings.HasPrefix(n.RecordID, "u"):
				vec = unit(-1, 1)
			}
			v.Docs[n.RecordID] = &VectorDoc{Version: n.Version, BodySHA256: n.BodySHA256, Spans: [][2]int{{0, len(n.Body)}}, Vectors: [][]float32{vec}}
		}
		writeEndpointSet(t, data, label, v)
	}
	return data
}

func writeJudges(t *testing.T, data string, judges ...JudgeCommand) {
	t.Helper()
	if err := writeJSON(filepath.Join(data, judgesFile), JudgeConfig{Judges: judges}); err != nil {
		t.Fatal(err)
	}
}

func fakeJudge(name, vendor string) JudgeCommand {
	return JudgeCommand{Name: name, Vendor: vendor, Argv: []string{os.Args[0], "-test.run=^TestFakeJudgeProcess$"}, Stdin: true}
}

func runAssessTest(t *testing.T, data string, extra ...string) (*AssessReport, string, error) {
	t.Helper()
	var out, errs strings.Builder
	args := append([]string{"assess", "--data", data, "--setup", "cand", "--baseline", "base", "--channel", "dense", "--resamples", "2000", "--max-load", "0"}, extra...)
	err := Main(context.Background(), args, &out, &errs)
	var rep AssessReport
	matches, _ := filepath.Glob(filepath.Join(data, "assess", "*", "report.json"))
	if len(matches) == 1 {
		if rerr := readJSON(matches[0], &rep); rerr != nil {
			t.Fatal(rerr)
		}
	}
	return &rep, out.String() + errs.String(), err
}

func assessLabels(t *testing.T, data string) map[string]int {
	t.Helper()
	qrels, err := LoadQrels(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, q := range qrels {
		out[q.Judge]++
	}
	return out
}

func TestAssessJudgesNewResultsAndDecides(t *testing.T) {
	data := assessFixture(t)
	writeJudges(t, data, fakeJudge("fake-a", "vendor-a"))
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE", "ok")
	t.Setenv("ANTHROPIC_API_KEY", "must-not-reach-the-judge")
	t.Setenv("CAIRN_TOKEN_FILE", "must-not-reach-the-judge")

	// --plan counts without calling a judge.
	rep, out, err := runAssessTest(t, data, "--plan")
	if err != nil || rep.Verdict != "no verdict" || rep.Pairs["to_judge"] != 20 || rep.Calls != 0 || !strings.Contains(rep.Reason, "plan only: 20 pairs") {
		t.Fatalf("plan: %v %+v\n%s", err, rep, out)
	}

	rep, out, err = runAssessTest(t, data)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if rep.Verdict != "better" || rep.Pairs["still_unjudged"] != 0 || rep.Calls != 1 || len(rep.Judges) != 1 || rep.Judges[0].Pairs != 20 {
		t.Fatalf("report %+v\n%s", rep, out)
	}
	j := rep.Judges[0]
	if j.Known != 6 || j.KnownExact != 6 || j.KnownMeanDif != 0 {
		t.Fatalf("known pairs %+v", j)
	}
	if got := assessLabels(t, data)["assess:fake-a"]; got != 20 {
		t.Fatalf("%d labels added", got)
	}
	if len(rep.Sensitivity) != 2 || rep.Comparison == nil || rep.Comparison.Difference.N != 20 {
		t.Fatalf("comparison %+v sensitivity %+v", rep.Comparison, rep.Sensitivity)
	}
	for _, want := range []string{"Verdict: **better**", "fake-a (vendor-a)", "Rule: Fixed before the run", "Not covered:"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	// The report carries no note or question text.
	b, _ := os.ReadFile(filepath.Join(data, "assess", "cand_dense--vs--base_dense", "report.json"))
	if regexp.MustCompile(`ANSWER|kaq|kbq|other matter`).Match(b) {
		t.Fatal("report JSON holds note or question text")
	}

	// A second run has nothing left to judge and gives the same verdict.
	rep, _, err = runAssessTest(t, data)
	if err != nil || rep.Verdict != "better" || rep.Pairs["to_judge"] != 0 || rep.Calls != 1 {
		t.Fatalf("rerun: %v %+v", err, rep)
	}
}

func TestAssessFallsBackAndReportsIt(t *testing.T) {
	data := assessFixture(t)
	writeJudges(t, data, JudgeCommand{Name: "busy", Vendor: "vendor-a", Argv: []string{os.Args[0], "-test.run=^TestFakeJudgeProcess$"}, Stdin: true}, fakeJudge("spare", "vendor-b"))
	counter := filepath.Join(t.TempDir(), "count")
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE", "ok")
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE_COUNT", counter)
	// The first judge grades one call, then runs out of quota.
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE_LIMIT", "1")
	rep, out, err := runAssessTest(t, data, "--batch-pairs", "5")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if rep.Verdict != "no verdict" || !strings.Contains(rep.Reason, "out of quota") || rep.Pairs["still_unjudged"] != 15 {
		t.Fatalf("both judges share the quota counter, so both stop: %+v", rep)
	}
	if len(rep.Fallbacks) != 2 || !strings.Contains(rep.Fallbacks[0], "busy is out of quota") || !strings.Contains(rep.Fallbacks[0], "continued with spare") {
		t.Fatalf("fallbacks %v", rep.Fallbacks)
	}
	if !strings.Contains(out, "Fallback: busy is out of quota") || !strings.Contains(out, "kept") {
		t.Errorf("report does not say what happened:\n%s", out)
	}
	if got := assessLabels(t, data)["assess:busy"]; got != 5 {
		t.Fatalf("graded pairs not kept: %d", got)
	}

	// Later, with quota back, the same command continues with the judge
	// that started the comparison and finishes.
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE_LIMIT", "")
	rep, out, err = runAssessTest(t, data, "--batch-pairs", "5")
	if err != nil || rep.Verdict != "better" || rep.Pairs["to_judge"] != 15 {
		t.Fatalf("resume: %v %+v\n%s", err, rep, out)
	}
	if labels := assessLabels(t, data); labels["assess:busy"] != 20 || labels["assess:spare"] != 0 {
		t.Fatalf("resume changed judge: %v", labels)
	}
}

func TestAssessRejectsBrokenJudge(t *testing.T) {
	data := assessFixture(t)
	writeJudges(t, data, fakeJudge("careless", "vendor-a"))
	t.Setenv("RETRIEVALEVAL_FAKE_JUDGE", "lenient")
	rep, out, err := runAssessTest(t, data)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if rep.Verdict != "no verdict" || rep.Calls != 2 || rep.Judges[0].Rejected != 2 || len(assessLabels(t, data)) != 1 {
		t.Fatalf("a judge that grades known non-answers 2 was accepted: %+v", rep)
	}
	if !strings.Contains(rep.Fallbacks[0], "careless failed twice") || !strings.Contains(rep.Reason, "out of quota or unavailable") {
		t.Fatalf("report %+v", rep)
	}
}

func TestAssessRefusesUnpinnedOrPartialSetups(t *testing.T) {
	data := assessFixture(t)
	v, err := LoadVectors(filepath.Join(data, "vectors", "cand.gob"))
	if err != nil {
		t.Fatal(err)
	}
	for id := range v.Docs {
		delete(v.Docs, id)
		break
	}
	writeEndpointSet(t, data, "cand", v)
	rep, _, err := runAssessTest(t, data)
	if err != nil || rep.Verdict != "no verdict" || !strings.Contains(rep.Reason, "covers 219 of 220") || rep.Calls != 0 {
		t.Fatalf("partial setup: %v %+v", err, rep)
	}
	delete(v.Identity, "model_sha256")
	writeEndpointSet(t, data, "cand", v)
	if rep, _, err = runAssessTest(t, data); err != nil || !strings.Contains(rep.Reason, "no model pin") {
		t.Fatalf("unpinned setup: %v %+v", err, rep)
	}
}

func TestHostedInstructionsKeepTheRubric(t *testing.T) {
	rubric, _, _ := strings.Cut(JudgeInstructions, "Judge the content")
	h := hostedInstructions()
	if !strings.HasPrefix(h, rubric) || strings.Contains(h, "full text at the path") || !strings.Contains(h, "Do not use tools") {
		t.Fatal(h)
	}
	got := parseJudgeReply("Here you go:\n```jsonl\n{\"q\":\"q1\",\"id\":\"ab\",\"grade\":2}\n`{\"q\":\"q1\",\"id\":\"cd\",\"grade\":0}`\nnot json {\n```")
	if len(got) != 2 || *got[0].Grade != 2 || got[1].ID != "cd" {
		t.Fatalf("parsed %+v", got)
	}
}

func TestJudgeSensitivityRule(t *testing.T) {
	better := Comparison{Verdict: "c better", Difference: Interval{Mean: 0.05, N: 200}, PValue: 0.01}
	unsure := Comparison{Verdict: "not separable with this set", Difference: Interval{Mean: 0.01, N: 200}, PValue: 0.3}
	if v, _ := judgeRobust("better", "r", map[string]Comparison{"a": better, "b": better}, "c", "b", 0.03); v != "better" {
		t.Fatalf("robust verdict changed: %s", v)
	}
	v, why := judgeRobust("better", "r", map[string]Comparison{"a": better, "stricter": unsure}, "c", "b", 0.03)
	if v != "not enough evidence" || !strings.Contains(why, "with stricter the verdict would be not enough evidence") {
		t.Fatalf("judge-dependent verdict kept: %s %s", v, why)
	}

	// Shares come from the known pairs of accepted calls only.
	dir := t.TempDir()
	if err := ensurePrivateDir(filepath.Join(dir, "calls")); err != nil {
		t.Fatal(err)
	}
	g := func(n int) *int { return &n }
	calls := []assessBatch{
		{Seq: 1, Judge: "j", Status: "accepted", Answers: []judgeAnswer{{}}, Known: []knownPair{{Want: 2, Got: g(1)}, {Want: 0, Got: g(0)}, {Want: 1, Got: g(2)}, {Want: 0, Got: g(0)}}},
		{Seq: 2, Judge: "j", Status: "rejected", Known: []knownPair{{Want: 2, Got: g(0)}}},
	}
	for _, c := range calls {
		if err := writeJSON(filepath.Join(dir, "calls", fmt.Sprintf("%04d-j.json", c.Seq)), c); err != nil {
			t.Fatal(err)
		}
	}
	lo, hi, err := knownShares(dir)
	if err != nil || lo != 0.25 || hi != 0.25 {
		t.Fatalf("shares %v %v %v", lo, hi, err)
	}
	// About that share of the new labels move; original labels never do.
	qrels := []Qrel{}
	for i := range 400 {
		qrels = append(qrels, Qrel{QuestionID: "q", RecordID: fmt.Sprint(i), Grade: 0, Judge: "assess:j"}, Qrel{QuestionID: "p", RecordID: fmt.Sprint(i), Grade: 0, Judge: "j1"})
	}
	l, err := shiftAssessLabels(qrels, 1, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(l.Relevant("q", 1)); n < 70 || n > 130 || len(l.Relevant("p", 1)) != 0 {
		t.Fatalf("%d of 400 new labels raised; original raised %d", n, len(l.Relevant("p", 1)))
	}
}

func TestJudgeEnvironmentDropsCredentials(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "x")
	t.Setenv("SOME_SERVICE_TOKEN", "x")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "x")
	t.Setenv("HARNESS_PANE", "x")
	t.Setenv("KEEP_ME", "1")
	env := strings.Join(judgeEnv([]string{"harness"}), "\n")
	for _, gone := range []string{"OPENAI_API_KEY", "SOME_SERVICE_TOKEN", "CLAUDE_CODE_SESSION_ID", "HARNESS_PANE"} {
		if strings.Contains(env, gone+"=") {
			t.Errorf("%s reached the judge", gone)
		}
	}
	if !strings.Contains(env, "KEEP_ME=1") {
		t.Error("ordinary variable dropped")
	}
}
