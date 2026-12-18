package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

func TestCAIRN423LargeCodexRefusalRollout(t *testing.T) {
	const (
		mebibyte  = 1 << 20
		blockSize = 128 << 10
	)
	// Include a small eligible row in each block, followed by a valid JSON
	// line above the record limit. Reuse the block so construction needs only
	// bounded memory and discovery does not have to decode large padding rows.
	padding := append([]byte("{}\n{}"), bytes.Repeat([]byte{' '}, blockSize-6)...)
	padding = append(padding, '\n')

	for _, paddingMiB := range []int{17, 65} {
		t.Run(fmt.Sprintf("%d_MiB_prefix", paddingMiB), func(t *testing.T) {
			f := codexFixture(t)
			// Exercise discovery independent of host I/O speed. The existing
			// locator tests separately exercise expiry and snapshot mutation.
			f.reader.Now = func() time.Time { return time.Unix(1, 0) }
			file, err := os.OpenFile(f.path, os.O_TRUNC|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			write := func(raw []byte) {
				t.Helper()
				if _, err := file.Write(raw); err != nil {
					t.Fatal(err)
				}
			}

			records := codexRefusalRecords(t)
			first := mustJSON(t, records[0])
			unrelated := bytes.ReplaceAll(first, []byte(turnID), []byte(nativeID))
			write(unrelated)
			prefixBytes := paddingMiB * mebibyte
			for offset := 0; offset < prefixBytes; offset += len(padding) {
				write(padding)
			}
			offset := int64(prefixBytes + len(unrelated))
			want := make([]Locator, 0, len(records))
			for _, record := range records {
				raw := mustJSON(t, record)
				digest := sha256.Sum256(raw)
				want = append(want, Locator{Offset: offset, Length: int64(len(raw)), SHA256: hex.EncodeToString(digest[:])})
				write(raw)
				offset += int64(len(raw))
			}

			got := findFixture(t, f.reader, f.cfg, f.state, turnID)
			if !slices.Equal(got, want) {
				t.Fatalf("large rollout locators = %+v, want %+v", got, want)
			}
			proof, err := f.reader.CodexRefusalProof(f.cfg, f.state, Attempt{CreatedAt: stamp(2), NativeTurnID: turnID},
				map[string]any{"at": epochStamp(t, stamp(2))}, got)
			if err != nil || proof["schema"] != "cairn.codex-refused-turn/1" || proof["native_turn_id"] != turnID {
				t.Fatalf("large rollout proof = %v, error = %v", proof, err)
			}

			if paddingMiB > 64 {
				// Change only the first row. The three records and their
				// locators at the tail stay valid but are no longer unique.
				if _, err := file.WriteAt(first, 0); err != nil {
					t.Fatal(err)
				}
				if got := findFixture(t, f.reader, f.cfg, f.state, turnID); got != nil {
					t.Fatalf("discovery missed the duplicate outside the tail: %+v", got)
				}
			}
		})
	}
}
