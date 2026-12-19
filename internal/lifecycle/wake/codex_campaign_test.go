package wake

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/procpeer"
)

func writeTestWSFrame(w io.Writer, payload []byte) error {
	var hdr []byte
	hdr = append(hdr, 0x81)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n < 65536:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, 127)
		hdr = append(hdr, ext[:]...)
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readTestWSFrame(r *bufio.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, nil
}

func TestOpenCodexAppServerExceedsOneMiBLifetimeReads(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "cairn-ws-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "codex.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		var secKey string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				done <- err
				return
			}
			if line == "\r\n" {
				break
			}
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "sec-websocket-key") {
				secKey = strings.TrimSpace(v)
			}
		}
		sum := sha1.Sum([]byte(secKey + codexWebSocketGUID))
		accept := base64.StdEncoding.EncodeToString(sum[:])
		if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n"); err != nil {
			done <- err
			return
		}
		for {
			raw, err := readTestWSFrame(br)
			if err != nil {
				done <- nil
				return
			}
			var req map[string]any
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			method, _ := req["method"].(string)
			id := req["id"]
			switch method {
			case "initialize":
				resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"ok": true}})
				_ = writeTestWSFrame(conn, resp)
			case "thread/start":
				resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": "thr-big", "preview": strings.Repeat("x", CodexMaxPeerBytes+1)}}})
				_ = writeTestWSFrame(conn, resp)
			case "turn/start":
				resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": "turn-big"}}})
				_ = writeTestWSFrame(conn, resp)
				// Stream 24 frames of 64 KiB (>1.5 MiB cumulative) before turn/completed.
				chunk := strings.Repeat("x", 64*1024)
				for i := 0; i < 24; i++ {
					note, _ := json.Marshal(map[string]any{
						"method": "item/agentMessage/delta",
						"params": map[string]any{"threadId": "thr-big", "delta": chunk},
					})
					if err := writeTestWSFrame(conn, note); err != nil {
						done <- err
						return
					}
				}
				fin, _ := json.Marshal(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{"threadId": "thr-big", "turn": map[string]any{"id": "turn-big", "status": "completed", "items": []string{strings.Repeat("x", CodexMaxPeerBytes+1)}}},
				})
				_ = writeTestWSFrame(conn, fin)
			}
		}
	}()

	selfRef, err := procpeer.ProcessRefOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	app, err := OpenCodexAppServer(ctx, sockPath, selfRef, "test-campaign")
	if err != nil {
		t.Fatalf("OpenCodexAppServer: %v", err)
	}
	defer app.Close()
	tid, err := app.StartThread(ctx, t.TempDir(), "gpt-5-codex", "never", "")
	if err != nil || tid != "thr-big" {
		t.Fatalf("StartThread: tid=%q err=%v", tid, err)
	}
	turnID, err := app.StartTurn(ctx, tid, "stream over 1 MiB")
	if err != nil || turnID != "turn-big" {
		t.Fatalf("StartTurn: turnID=%q err=%v", turnID, err)
	}
	res, err := app.WaitTurn(ctx, tid, turnID, 10*time.Second)
	if err != nil || res.TerminalClass != "completed" {
		t.Fatalf("WaitTurn failed past 1 MiB lifetime reads: res=%+v err=%v", res, err)
	}
}

func TestClassifyCodexErrorParamsAuthAndQuota(t *testing.T) {
	code, _, quota := classifyCodexErrorParams(map[string]any{
		"message": "HTTP 401 from provider",
		"code":    "http_connection_failed_401",
	})
	if code != "authentication_failed" || !quota {
		t.Fatalf("expected authentication_failed with quota=true for 401, got code=%q quota=%v", code, quota)
	}

	code, _, quota = classifyCodexErrorParams(map[string]any{
		"message": "turn failed: unauthorized API key",
	})
	if code != "authentication_failed" || !quota {
		t.Fatalf("expected authentication_failed for unauthorized message, got code=%q quota=%v", code, quota)
	}

	code, _, quota = classifyCodexErrorParams(map[string]any{
		"message": "HTTP 429 rate_limit exceeded",
	})
	if code != "quota_exhausted" || !quota {
		t.Fatalf("expected quota_exhausted for 429, got code=%q quota=%v", code, quota)
	}

	// UUID containing -401- segment must not false-trigger HTTP 401 detection.
	code, _, quota = classifyCodexErrorParams(map[string]any{
		"message": "thread 11111111-401-4111-8111-111111111111 timed out",
	})
	if quota || code == "authentication_failed" {
		t.Fatalf("unexpected 401 false positive on UUID segment: code=%q quota=%v", code, quota)
	}
}
