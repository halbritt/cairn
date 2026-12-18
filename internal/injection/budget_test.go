package injection

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestModelFields(t *testing.T) {
	for _, test := range []struct{ raw, visible string }{
		{`{"systemMessage":"display only","cairn":{"tool_capture":true}}`, ""},
		{`{"hookSpecificOutput":{"additionalContext":"é\n漢"},"systemMessage":"hidden"}`, "é\n漢"},
		{`{"decision":"block","reason":"🪨"}`, "🪨"},
		{`{"decision":"continue","reason":"follow up"}`, "follow up"},
		{`{"continue":false,"stopReason":"refused"}`, ""},
		{`{"injectSteps":[{"ephemeralMessage":"queue"},{"systemMessage":{"systemMessage":"recall"}}]}`, "queuerecall"},
	} {
		n, err := ReplyBytes([]byte(test.raw))
		if err != nil || n != len(test.visible) {
			t.Fatalf("%q: got %d, %v, want %d", test.raw, n, err, len(test.visible))
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestOutputBoundary(t *testing.T) {
	if !errors.Is(Path("unclassified").Check(1), ErrBudget) {
		t.Fatal("unbudgeted writer allowed")
	}
	for _, name := range Paths() {
		path := Path(name)
		limit := path.Limit()
		if limit <= 0 || path.Check(limit) != nil || path.Check(limit+1) == nil {
			t.Fatalf("invalid bound for %s", path)
		}
	}
	var out bytes.Buffer
	var reports int
	report := func(p Path, n int) {
		reports++
		if p != Cue || n != Cue.Limit() || out.Len() == 0 {
			t.Fatalf("unexpected report: %s, %d", p, n)
		}
	}
	reply := func(extra string) []byte {
		return []byte(`{"hookSpecificOutput":{"additionalContext":"` + strings.Repeat("é", Cue.Limit()/2) + extra + `"}}`)
	}
	if err := WriteReply(&out, Path("unclassified"), reply(""), report); !errors.Is(err, ErrBudget) || out.Len() != 0 || reports != 0 {
		t.Fatal("unbudgeted output escaped", err)
	}
	if err := WriteReply(&out, Cue, reply("a"), report); !errors.Is(err, ErrBudget) || out.Len() != 0 {
		t.Fatal(err, out.Len())
	}
	if err := WriteReply(shortWriter{}, Cue, reply(""), report); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if err := WriteReply(io.Discard, Cue, []byte(`{"systemMessage":"a"}`), report); err != nil || reports != 0 {
		t.Fatal(err, reports)
	}
	if err := WriteReply(&out, Cue, reply(""), report); err != nil || reports != 1 || !bytes.Equal(out.Bytes(), reply("")) {
		t.Fatal(err, reports)
	}
}
