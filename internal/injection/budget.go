// Package injection measures model-facing UTF-8 text at the output boundary.
// Reporters get a fixed path and a count. They never receive the reply.
package injection

import (
	"encoding/json"
	"errors"
	"io"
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
	Channel      Path = "channel"
)

// Paths is the closed set accepted by session rollups, including when
// reading records from before the marker was reserved.
func Paths() []string {
	return []string{string(Start), string(Prompt), string(Memory), string(Coordination), string(Cue), string(Stop), string(Joined), string(Wake), string(Channel)}
}

// Limit is the outer text bound. Tighter renderer grants and harness limits
// on serialized JSON still apply before this check.
func (p Path) Limit() int {
	switch p {
	case Memory, Start, Prompt:
		// Maximum configured recall and room for a 512-byte capture
		// warning, the instruction and separators.
		return 65536 + 1024
	case Coordination, Stop:
		// Maximum bound grant plus control text, identity, handoff
		// and campaign additions outside the grant.
		return 65536 + 16384
	case Cue:
		return 2048
	case Joined:
		return Memory.Limit() + Coordination.Limit() + 2
	case Wake:
		return 1024
	case Channel:
		return 1536
	default:
		return 0
	}
}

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
