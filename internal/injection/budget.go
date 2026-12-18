// Package injection measures model-facing UTF-8 text at the output boundary.
// Reporters get a fixed path and a count. They never receive the reply.
package injection

import (
	"encoding/json"
	"errors"
	"io"
	"sort"
)

type Path string

const (
	// Marker separates final model output from inbox delivery statistics.
	Marker            = "cairn-injection/1"
	Start        Path = "start"
	Prompt       Path = "prompt"
	Memory       Path = "memory"
	Coordination Path = "coordination"
	Cue          Path = "cue"
	Stop         Path = "stop"
	Joined       Path = "joined"
	Wake         Path = "wake"
	Terminal     Path = "terminal"
	Channel      Path = "channel"
)

// A count can enter the session rollup exactly when it has a budget.
// Keep admission, rendering and the list of reportable paths together.
const (
	memoryLimit       = 65536 + 1024  // recall, capture warning and instruction
	coordinationLimit = 65536 + 16384 // grant, controls, identity and advisories
	wakeLimit         = 1024
)

var limits = map[Path]int{
	Start: memoryLimit, Prompt: memoryLimit, Memory: memoryLimit,
	Coordination: coordinationLimit, Stop: coordinationLimit,
	Cue: 2048, Joined: memoryLimit + coordinationLimit + 2,
	Wake: wakeLimit, Terminal: wakeLimit, Channel: 1536,
}

// Paths is the closed set accepted by session rollups, including when
// reading records from before the marker was reserved.
func Paths() []string {
	paths := make([]string, 0, len(limits))
	for p := range limits {
		paths = append(paths, string(p))
	}
	sort.Strings(paths)
	return paths
}

// Limit is the outer text bound. Tighter renderer grants and harness limits
// on serialized JSON still apply before this check.
func (p Path) Limit() int { return limits[p] }

var ErrBudget = errors.New("model-visible output exceeds its byte budget or has no budget")

func (p Path) Check(size int) error {
	if limit := p.Limit(); limit == 0 || size < 0 || size > limit {
		return ErrBudget
	}
	return nil
}

// ReplyBytes counts decoded text, including any separators the writer
// inserted. Top-level systemMessage is for the user. Antigravity's nested
// systemMessage is a model instruction. A blocked hook's stopReason is
// diagnostic, unlike an inbox continuation's decision reason.
func ReplyBytes(raw []byte) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var reply struct {
		Hook struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		Steps    []struct {
			Message string `json:"ephemeralMessage"`
			System  struct {
				Text string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, errors.New("invalid lifecycle reply")
	}
	n := len(reply.Hook.Context)
	if reply.Decision == "block" || reply.Decision == "continue" {
		n += len(reply.Reason)
	}
	for _, step := range reply.Steps {
		n += len(step.Message) + len(step.System.Text)
	}
	return n, nil
}

// WriteReply refuses before writing any part of oversized context. A short
// or failed write never counts as an injection.
func WriteReply(w io.Writer, p Path, raw []byte, report func(Path, int)) error {
	size, err := ReplyBytes(raw)
	if err != nil {
		return err
	}
	if err := p.Check(size); err != nil {
		return err
	}
	n, err := w.Write(raw)
	if err != nil {
		return err
	}
	if n != len(raw) {
		return io.ErrShortWrite
	}
	if size > 0 && report != nil {
		report(p, size)
	}
	return nil
}
