package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

type noLifecyclePanicReader struct{}

func (noLifecyclePanicReader) Read([]byte) (int, error) {
	panic("unknown lifecycle command must not read stdin")
}

var _ io.Reader = noLifecyclePanicReader{}

func TestLifecyclePublicCommandAbsent(t *testing.T) {
	t.Setenv("CAIRN_DATABASE_URL", "postgresql://forbidden.invalid/never")
	for _, args := range [][]string{
		{"lifecycle"},
		{"lifecycle", "check"},
		{"lifecycle", "coordination"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			_, err := run(context.Background(), args, noLifecyclePanicReader{})
			if core.Code(err) != "INVALID_REQUEST" {
				t.Fatalf("expected INVALID_REQUEST for %v, got %v", args, err)
			}
			if _, code := commandEnvelope(nil, err); code == 0 {
				t.Fatalf("expected non-zero exit code for %v", args)
			}
		})
	}
	if strings.Contains(help, "\n  lifecycle ") {
		t.Fatal("help still advertises dead lifecycle command")
	}
}
