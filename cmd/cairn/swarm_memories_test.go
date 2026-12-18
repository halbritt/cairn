package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

const memoryTestID = "78f1a021-9320-4754-8626-dd0aa5cc09e6"
const memoryDetailPath = "/api/swarm/memories/detail?id=" + memoryTestID + "&version=3"

type memoryFixture struct {
	repo, query, kind string
	limit, offset     int
	local             bool
	err               error
}

func (m *memoryFixture) SwarmMemories(_ context.Context, repo string, local bool, q, kind string, limit, offset int, allow func(core.SwarmMemory) bool) (core.SwarmMemoryPage, error) {
	m.repo, m.local, m.query, m.kind, m.limit, m.offset = repo, local, q, kind, limit, offset
	if allow == nil || allow(core.SwarmMemory{Body: "password=secretPassword"}) {
		return core.SwarmMemoryPage{}, errors.New("unsafe reader")
	}
	return core.SwarmMemoryPage{Records: []core.SwarmMemory{{RecordID: memoryTestID, Version: 3, Summary: "Orchard"}}, Kinds: []string{"note"}, More: true, NextOffset: offset + 1}, m.err
}

func (m *memoryFixture) SwarmMemoryDetail(_ context.Context, repo string, local bool, id string, version int, allow func(core.SwarmMemory) bool) (core.SwarmMemory, error) {
	m.repo, m.local = repo, local
	if allow == nil || id != memoryTestID || version != 3 {
		return core.SwarmMemory{}, errors.New("detail selection changed")
	}
	return core.SwarmMemory{RecordID: id, Version: version, Body: "Full note"}, m.err
}

func TestSwarmMemoriesSessionAndScope(t *testing.T) {
	s := newSwarmTestServer(t, nil, "orchard", swarmNoPanes)
	reader := &memoryFixture{}
	s.server.memories = reader
	for _, path := range []string{"/memories", "/memories.css", "/memories.js"} {
		resp, raw := s.do("GET", path, nil, nil)
		if path == "/memories.js" {
			for _, legacy := range []string{"record.sensitivity", "page.local", "Local only", "Shareable memories only"} {
				if strings.Contains(string(raw), legacy) {
					t.Errorf("memory view still presents retired visibility labels: %s", legacy)
				}
			}
		}
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	list := "/api/swarm/memories"
	for _, path := range []string{list, memoryDetailPath} {
		if resp, _ := s.do("GET", path, nil, nil); resp.StatusCode != 401 {
			t.Fatal("unauthenticated memory read", resp.StatusCode)
		}
	}
	s.login()
	for _, path := range []string{list, memoryDetailPath} {
		if resp, _ := s.do("GET", path, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); resp.StatusCode != 403 {
			t.Fatal("cross site", resp.StatusCode)
		}
		if resp, _ := s.do("POST", path, nil, map[string]string{"X-CSRF-Token": s.csrf}); resp.StatusCode != 405 {
			t.Fatal("POST", resp.StatusCode)
		}
	}
	for _, suffix := range []string{"?repo=other", "?local=true", "?q=x&q=y", "?q=%ff", "?q=%00", "?id=" + memoryTestID, "/detail?id=" + memoryTestID, "/detail?id=bad&version=1", "/detail?q=secret", "/detail?id=" + memoryTestID + "&version=-2"} {
		if resp, _ := s.do("GET", list+suffix, nil, nil); resp.StatusCode != 400 {
			t.Fatalf("%q: %d", suffix, resp.StatusCode)
		}
	}
	if reader.repo != "" {
		t.Fatal("invalid request reached store")
	}
	resp, raw := s.do("GET", list+"?q=caf%C3%A9&kind=note&limit=10&offset=5", nil, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || reader.repo != "orchard" || !reader.local || reader.query != "café" || reader.kind != "note" || reader.limit != 10 || reader.offset != 5 || !strings.Contains(string(raw), `"local":true`) || strings.Contains(string(raw), `"body"`) {
		t.Fatalf("unexpected list %+v %s", reader, raw)
	}
	resp, raw = s.do("GET", memoryDetailPath, nil, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(string(raw), "Full note") {
		t.Fatalf("detail %d %s", resp.StatusCode, raw)
	}
	for code, want := range map[string]int{"NOT_FOUND": 404, "AUTHORITY_DENIED": 404, "VERSION_CONFLICT": 404, "INVALID_REQUEST": 400, "INTERNAL": 503} {
		reader.err = &core.Error{Code: code, Message: "internal information"}
		resp, raw = s.do("GET", memoryDetailPath, nil, nil)
		if resp.StatusCode != want || strings.Contains(string(raw), "internal information") || strings.Contains(string(raw), "Full note") {
			t.Errorf("error %s: %d %s", code, resp.StatusCode, raw)
		}
	}
	s.do("POST", "/api/auth/logout", nil, map[string]string{"X-CSRF-Token": s.csrf})
	if resp, _ := s.do("GET", memoryDetailPath, nil, nil); resp.StatusCode != 401 {
		t.Fatal("read after logout")
	}
}

func TestSwarmMemoriesNetworkDoors(t *testing.T) {
	for _, door := range []swarmDoor{swarmDoorPublic, swarmDoorTailnet} {
		s := newSwarmPublicTestServer(t)
		if door == swarmDoorTailnet {
			s = newSwarmTailnetTestServer(t)
		}
		id, _, err := s.issueDoorSession(door)
		if err != nil {
			t.Fatal(err)
		}
		cookie := s.sessionCookie(door, id, 0)
		for _, path := range []string{"/api/swarm/memories", memoryDetailPath} {
			reader := &memoryFixture{}
			s.memories = reader
			res := func() *http.Response {
				if door == swarmDoorPublic {
					return publicRequest(s, "GET", path, swarmTestAccessHost, "", "", nil, "", cookie).Result()
				}
				return (swarmDoorRequest{path: path, host: swarmTestTailnetHost, tailnet: true, header: swarmTailnetHeader(nil), cookies: []*http.Cookie{cookie}}).do(s).Result()
			}()
			var data map[string]any
			err := json.NewDecoder(res.Body).Decode(&data)
			res.Body.Close()
			if res.StatusCode != 200 || err != nil || reader.repo != "fixture" || reader.local || data["local"] == true {
				t.Errorf("door %d, path %s: %d %+v", door, path, res.StatusCode, data)
			}
		}
	}
}

func TestSwarmMemoriesWholeRecordPolicy(t *testing.T) {
	token := strings.Repeat("a", 32)
	s := newSwarmServer(nil, "fixture", 8087, token, swarmNoPanes)
	public := strings.Repeat("z", 38)
	s.publicTokenHash = sha256.Sum256([]byte(public))
	s.publicTokenLength = len(public)
	ctx := context.Background()
	if !s.memoryVisible(ctx, core.SwarmMemory{Body: "Orchard exports UTC."}) {
		t.Fatal("ordinary record hidden")
	}
	for _, r := range []core.SwarmMemory{
		{Body: strings.Repeat("public ", 80) + "password=secretPassword"},
		{Body: "prefix " + token + " suffix"}, {Body: "prefix " + public + " suffix"},
		{Scope: core.Scope{TaskID: "private-council"}}, {Scope: core.Scope{RunID: token}},
		{ObservedWriter: "https://user:pass@example.test"},
	} {
		if s.memoryVisible(ctx, r) {
			t.Error("unsafe field admitted")
		}
	}
}
