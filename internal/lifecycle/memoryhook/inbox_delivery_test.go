package memoryhook

import (
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestInboxRequestControlReplySummary(t *testing.T) {
	finishReply := array(value.Text("fixture-inbox"), value.Text("finish-reply"))
	completion := array(value.Text("fixture-inbox"), value.Text("complete"))
	response := array(value.Text("fixture-inbox"), value.Text("respond"))
	separate := value.Mapping(value.Field("completion", completion), value.Field("response", response))
	all := clone(separate)
	all.Set("finish_reply", finishReply)

	for _, tc := range []struct {
		name         string
		context      *value.Value
		preferFinish bool
		wantArgv     *value.Value
		textBudget   int
	}{
		{"compact", all, true, value.Mapping(value.Field("finish_reply", finishReply)), 223},
		{"explicit", all, false, separate, 233},
		{"older context", separate, true, separate, 233},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control, err := renderInboxRequestControl("a", tc.context, tc.preferFinish)
			if err != nil {
				t.Fatal(err)
			}
			prose, argv, ok := strings.Cut(control, "\n")
			// With a one-byte sender, each cue must fit the previous prose
			// allocation so the unchanged argv can use the same grant budget.
			if !ok || len(prose)+1 > tc.textBudget ||
				!strings.Contains(prose, "New replies include a summary for results over 280 UTF-8 bytes.") {
				t.Fatalf("unexpected request cue (%d bytes): %q", len(prose)+1, control)
			}
			gotArgv, err := value.DecodeText([]byte(argv), "utf-8", 0)
			if err != nil || !inboxEqual(gotArgv, tc.wantArgv) {
				t.Fatalf("issued command changed: %s (%v)", argv, err)
			}
		})
	}
}
