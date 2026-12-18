package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Every conversation in these tests is invented. The marker stands where a
// real store holds prompt, message and tool text.
const (
	agyFixtureNative = "0d5c2f6e-8a41-4c1b-9e57-3f2a6b7c8d90"
	agyFixtureMarker = "PRIVATE_STORE_MARKER"

	agyFixtureStepSQL       = swarmAgyStepTable + "`error_details` blob,`permissions` blob,`task_details` blob,`render_info` blob,`step_payload` blob,`step_format` integer NOT NULL DEFAULT 0,PRIMARY KEY (`idx`))"
	agyFixtureGenerationSQL = swarmAgyGenerationTable + "`size` integer NOT NULL DEFAULT 0,PRIMARY KEY (`idx`))"
)

func agyNumber(number int, value uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, uint64(number)<<3), value)
}

func agyBytes(number int, body ...[]byte) []byte {
	joined := bytes.Join(body, nil)
	return append(binary.AppendUvarint(binary.AppendUvarint(nil, uint64(number)<<3|2), uint64(len(joined))), joined...)
}

func agyText(size int) []byte {
	return []byte(strings.Repeat(agyFixtureMarker+" ", size/len(agyFixtureMarker)+1))[:size]
}

// agyRequest is one model request, as a CortexStepGeneratorMetadata.
type agyRequest struct {
	input, cacheRead, cacheWrite uint64
	window                       uint64 // max_context_tokens; 0 leaves the context window metadata out
	model                        string
	steps                        []uint64
	prompt                       int    // bytes of invented prompt text
	failure                      string // the error of a request that the model did not count
	unpacked                     bool   // step indices as one field each, not packed in one
	raw                          []byte // a whole record, in place of the fields above
}

func (request agyRequest) encode() []byte {
	if request.raw != nil {
		return request.raw
	}
	text := agyText(request.prompt)
	chat := [][]byte{agyBytes(1, text[:len(text)/8])}
	for message := text[len(text)/8:]; len(message) > 0; {
		size := min(len(message), 3000)
		chat, message = append(chat, agyBytes(2, agyBytes(3, message[:size]))), message[size:]
	}
	usage := [][]byte{agyNumber(1, 1530)}
	for number, count := range map[int]uint64{2: request.input, 4: request.cacheWrite, 5: request.cacheRead} {
		if count != 0 {
			usage = append(usage, agyNumber(number, count))
		}
	}
	sort.Slice(usage, func(i, j int) bool { return usage[i][0] < usage[j][0] })
	start := [][]byte{agyNumber(2, ^uint64(0))}
	if request.window != 0 {
		start = append(start, agyBytes(10, agyNumber(1, 123), agyNumber(4, request.window)))
	}
	chat = append(chat, agyNumber(3, 1530), agyBytes(4, usage...), agyBytes(9, start...),
		agyBytes(19, []byte(request.model)), agyBytes(21, []byte("Invented Model (High)")))
	record := [][]byte{agyBytes(1, chat...)}
	if len(request.steps) > 0 {
		var packed []byte
		for _, step := range request.steps {
			if request.unpacked {
				record = append(record, agyNumber(2, step))
			}
			packed = binary.AppendUvarint(packed, step)
		}
		if !request.unpacked {
			record = append(record, agyBytes(2, packed))
		}
	}
	record = append(record, agyBytes(3, text[:min(len(text), 500)]), agyBytes(4, []byte("invented-execution")))
	if request.failure != "" {
		record = append(record, agyBytes(5, []byte(request.failure)))
	}
	return bytes.Join(record, nil)
}

type agyStep struct {
	kind    int
	created time.Time // zero leaves the step without a time
	payload int       // bytes of invented step content
	// For the start reading: the whole step message in place of invented
	// content, a step without a payload, a payload format other than 0, and
	// metadata in place of the time.
	message []byte
	absent  bool
	format  int
	meta    []byte
	// Values that replace those of the row, by column number: a column of
	// another storage class than the client writes.
	columns map[int]any
}

func (step agyStep) metadata() []byte {
	if step.meta != nil {
		return step.meta
	}
	var metadata [][]byte
	if !step.created.IsZero() {
		metadata = append(metadata, agyBytes(1, agyNumber(1, uint64(step.created.Unix())), agyNumber(2, uint64(step.created.Nanosecond()))))
	}
	return bytes.Join(append(metadata, agyNumber(3, 2), agyBytes(4, []byte(agyFixtureMarker+" tool call")), agyNumber(11, 1530)), nil)
}

type agyStore struct {
	pageSize int
	reserved int // bytes at the end of each page that hold no content
	perLeaf  int // rows on one b-tree leaf; 0 fills a leaf
	requests []agyRequest
	steps    []agyStep
	// The row key of the first step. The client starts at 0; SQLite also
	// takes a negative key.
	firstStep int64
	// The SQL text of the two tables, when it differs from the client's.
	stepSQL, generationSQL string
	legacy                 bool // rollback-journal mode in place of write-ahead mode
	// Bytes of a third column on each entry of the step-type index. The
	// client's entries hold two integers; a wider entry reaches the rule by
	// which SQLite moves part of an index entry to overflow pages.
	indexPad int
}

// build lays the store out as a SQLite database file.
func (store agyStore) build(t *testing.T) []byte {
	t.Helper()
	fixture := &agySQLite{t: t, pageSize: store.pageSize, usable: store.pageSize - store.reserved}
	schema, steps, index, generations := fixture.alloc(), fixture.alloc(), fixture.alloc(), fixture.alloc()
	var rows []agyRow
	var entries [][2]int
	for number, step := range store.steps {
		key := store.firstStep + int64(number)
		var payload any = agyText(step.payload)
		switch {
		case step.absent:
			payload = nil
		case step.message != nil:
			payload = step.message
		}
		values := []any{nil, step.kind, 3, 0, step.metadata(), nil, nil, nil, nil, payload, step.format}
		for column, value := range step.columns {
			values[column] = value
		}
		rows = append(rows, agyRow{key, agyRecord(values...)})
		entries = append(entries, [2]int{step.kind, int(key)})
	}
	fixture.table(steps, rows, store.perLeaf)
	sort.Slice(entries, func(i, j int) bool {
		return entries[i][0] < entries[j][0] || entries[i][0] == entries[j][0] && entries[i][1] < entries[j][1]
	})
	var records [][]byte
	for _, entry := range entries {
		if store.indexPad > 0 {
			records = append(records, agyRecord(entry[0], entry[1], agyText(store.indexPad)))
			continue
		}
		records = append(records, agyRecord(entry[0], entry[1]))
	}
	fixture.index(index, records, store.perLeaf)
	rows = nil
	for number, request := range store.requests {
		rows = append(rows, agyRow{int64(number), agyRecord(nil, request.encode(), 0)})
	}
	fixture.table(generations, rows, store.perLeaf)
	stepSQL, generationSQL := agyFixtureStepSQL, agyFixtureGenerationSQL
	if store.stepSQL != "" {
		stepSQL = store.stepSQL
	}
	if store.generationSQL != "" {
		generationSQL = store.generationSQL
	}
	perLeaf := store.perLeaf
	if store.pageSize < 1024 {
		perLeaf = 1
	}
	fixture.table(schema, []agyRow{
		{1, agyRecord("table", "steps", "steps", int(steps), stepSQL)},
		{2, agyRecord("index", "idx_steps_step_type", "steps", int(index), swarmAgyStepTypeIndex)},
		{3, agyRecord("table", "gen_metadata", "gen_metadata", int(generations), generationSQL)},
	}, perLeaf)
	return fixture.bytes(store.legacy)
}

// agySQLite writes SQLite pages by hand, so that the reader's tests need no
// SQLite library. TestSwarmWindowAgyFixtureIsSQLite checks its files with the
// sqlite3 program where one is installed.
type agySQLite struct {
	t        *testing.T
	pageSize int
	usable   int // the page size less the reserved bytes
	pages    [][]byte
}

type agyRow struct {
	key    int64
	record []byte
}

func (f *agySQLite) alloc() uint32 {
	f.pages = append(f.pages, make([]byte, f.pageSize))
	return uint32(len(f.pages))
}

func agySQLiteVarint(out []byte, value uint64) []byte {
	if value>>56 != 0 {
		// SQLite's longest form: seven bits in each of eight bytes, then a
		// whole byte. A negative row key takes this form.
		for shift := 57; shift >= 8; shift -= 7 {
			out = append(out, byte(value>>shift)&0x7f|0x80)
		}
		return append(out, byte(value))
	}
	groups := []byte{byte(value & 0x7f)}
	for value >>= 7; value != 0; value >>= 7 {
		groups = append([]byte{byte(value&0x7f) | 0x80}, groups...)
	}
	return append(out, groups...)
}

// agyRecord encodes a row in SQLite's record format.
func agyRecord(values ...any) []byte {
	var header, body []byte
	for _, value := range values {
		switch value := value.(type) {
		case nil:
			header = append(header, 0)
		case int:
			switch {
			case value == 0 || value == 1:
				header = append(header, byte(8+value))
			case value >= -128 && value <= 127:
				header, body = append(header, 1), append(body, byte(value))
			case value >= -32768 && value <= 32767:
				header, body = append(header, 2), binary.BigEndian.AppendUint16(body, uint16(value))
			default:
				header, body = append(header, 6), binary.BigEndian.AppendUint64(body, uint64(value))
			}
		case string:
			header, body = agySQLiteVarint(header, uint64(13+2*len(value))), append(body, value...)
		case []byte:
			header, body = agySQLiteVarint(header, uint64(12+2*len(value))), append(body, value...)
		case float64:
			header, body = append(header, 7), binary.BigEndian.AppendUint64(body, math.Float64bits(value))
		}
	}
	size := len(header) + 1
	if size > 127 {
		size++
	}
	return append(append(agySQLiteVarint(nil, uint64(size)), header...), body...)
}

// payload returns the bytes of a record that stay in its cell. It puts the
// rest on a chain of new overflow pages.
func (f *agySQLite) payload(record []byte, index bool) []byte {
	usable := f.usable
	limit := usable - 35
	if index {
		limit = (usable-12)*64/255 - 23
	}
	local := len(record)
	if local > limit {
		least := (usable-12)*32/255 - 23
		if local = least + (len(record)-least)%(usable-4); local > limit {
			local = least
		}
	}
	cell := append([]byte(nil), record[:local]...)
	if rest := record[local:]; len(rest) > 0 {
		cell = binary.BigEndian.AppendUint32(cell, uint32(len(f.pages)+1))
		for len(rest) > 0 {
			page := f.pages[f.alloc()-1]
			if rest = rest[copy(page[4:f.usable], rest):]; len(rest) > 0 {
				binary.BigEndian.PutUint32(page, uint32(len(f.pages)+1))
			}
		}
	}
	return cell
}

// write lays cells out on a b-tree page.
func (f *agySQLite) write(number uint32, kind byte, cells [][]byte, right uint32) {
	f.t.Helper()
	page, base, head := f.pages[number-1], 0, 8
	if number == 1 {
		base = 100
	}
	if kind == swarmAgyTableInterior || kind == swarmAgyIndexInterior {
		head = 12
		binary.BigEndian.PutUint32(page[base+8:], right)
	}
	at := f.usable
	for position, cell := range cells {
		at -= len(cell)
		if at < base+head+2*len(cells) {
			f.t.Fatalf("fixture page %d cannot hold its %d cells", number, len(cells))
		}
		copy(page[at:], cell)
		binary.BigEndian.PutUint16(page[base+head+2*position:], uint16(at))
	}
	page[base] = kind
	binary.BigEndian.PutUint16(page[base+3:], uint16(len(cells)))
	binary.BigEndian.PutUint16(page[base+5:], uint16(at))
}

// table writes rows, in key order, as a table b-tree with its root on a page
// that the caller allocated.
func (f *agySQLite) table(root uint32, rows []agyRow, perLeaf int) {
	f.t.Helper()
	type child struct {
		page uint32
		key  int64
	}
	var leaves [][][]byte
	var keys []int64
	room := 0
	for _, row := range rows {
		cell := agySQLiteVarint(agySQLiteVarint(nil, uint64(len(row.record))), uint64(row.key))
		cell = append(cell, f.payload(row.record, false)...)
		if last := len(leaves) - 1; last < 0 || room < len(cell)+2 || perLeaf > 0 && len(leaves[last]) == perLeaf {
			leaves, keys, room = append(leaves, nil), append(keys, 0), f.usable-112
		}
		last := len(leaves) - 1
		leaves[last], keys[last], room = append(leaves[last], cell), row.key, room-len(cell)-2
	}
	if len(leaves) <= 1 {
		var cells [][]byte
		if len(leaves) == 1 {
			cells = leaves[0]
		}
		f.write(root, swarmAgyTableLeaf, cells, 0)
		return
	}
	var children []child
	for position, cells := range leaves {
		page := f.alloc()
		f.write(page, swarmAgyTableLeaf, cells, 0)
		children = append(children, child{page, keys[position]})
	}
	interior := func(page uint32, group []child) {
		var cells [][]byte
		for _, member := range group[:len(group)-1] {
			cells = append(cells, agySQLiteVarint(binary.BigEndian.AppendUint32(nil, member.page), uint64(member.key)))
		}
		f.write(page, swarmAgyTableInterior, cells, group[len(group)-1].page)
	}
	// A small fan-out gives a tree of three levels from a few dozen rows.
	fanout := 4
	if perLeaf == 0 {
		fanout = 32
	}
	// One more than the fan-out still makes a page: the grouping below gives
	// the last page of a level an extra child in place of a page with one.
	for len(children) > fanout+1 {
		var parents []child
		for len(children) > 0 {
			size := min(fanout, len(children))
			if len(children)-size == 1 {
				size++
			}
			page := f.alloc()
			interior(page, children[:size])
			parents, children = append(parents, child{page, children[size-1].key}), children[size:]
		}
		children = parents
	}
	interior(root, children)
}

// index writes entries, in key order, as an index b-tree of one or two levels.
func (f *agySQLite) index(root uint32, records [][]byte, perLeaf int) {
	f.t.Helper()
	cells := func(records [][]byte) [][]byte {
		var cells [][]byte
		for _, record := range records {
			cells = append(cells, append(agySQLiteVarint(nil, uint64(len(record))), f.payload(record, true)...))
		}
		return cells
	}
	if perLeaf <= 0 || len(records) <= perLeaf {
		f.write(root, swarmAgyIndexLeaf, cells(records), 0)
		return
	}
	var dividers [][]byte
	for {
		size := min(perLeaf, len(records))
		if len(records)-size == 1 {
			size++
		}
		page := f.alloc()
		f.write(page, swarmAgyIndexLeaf, cells(records[:size]), 0)
		if records = records[size:]; len(records) == 0 {
			f.write(root, swarmAgyIndexInterior, dividers, page)
			return
		}
		// An interior entry is itself an index entry, between two children.
		dividers = append(dividers, append(binary.BigEndian.AppendUint32(nil, page), cells(records[:1])[0]...))
		records = records[1:]
	}
}

func (f *agySQLite) bytes(legacy bool) []byte {
	agyHeader(f.pages[0], f.pageSize, f.pageSize-f.usable, len(f.pages))
	if legacy {
		f.pages[0][18], f.pages[0][19] = 1, 1
	}
	return bytes.Join(f.pages, nil)
}

// agyHeader writes the database header of a store in write-ahead mode.
func agyHeader(header []byte, pageSize, reserved, pages int) {
	copy(header, "SQLite format 3\x00")
	binary.BigEndian.PutUint16(header[16:], uint16(pageSize)) // 65536 is stored as 1
	if pageSize == 65536 {
		binary.BigEndian.PutUint16(header[16:], 1)
	}
	header[18], header[19], header[20] = 2, 2, byte(reserved)
	header[21], header[22], header[23] = 64, 32, 32
	binary.BigEndian.PutUint32(header[24:], 1)
	binary.BigEndian.PutUint32(header[28:], uint32(pages))
	binary.BigEndian.PutUint32(header[40:], 1)
	binary.BigEndian.PutUint32(header[44:], 4)
	binary.BigEndian.PutUint32(header[56:], 1)
	binary.BigEndian.PutUint32(header[60:], 1)
	binary.BigEndian.PutUint32(header[92:], 1)
	binary.BigEndian.PutUint32(header[96:], 3046001)
}

// agySharedCells is a b-tree page whose cell pointers all name one cell.
// SQLite writes no such page. first is page 1, which starts with the header.
func agySharedCells(pageSize int, first bool, kind byte, pointers int, cell []byte, right uint32) []byte {
	page, base, head := make([]byte, pageSize), 0, 8
	if first {
		base = 100
	}
	if kind == swarmAgyTableInterior || kind == swarmAgyIndexInterior {
		head = 12
		binary.BigEndian.PutUint32(page[base+8:], right)
	}
	at := pageSize - len(cell)
	copy(page[at:], cell)
	for position := 0; position < pointers; position++ {
		binary.BigEndian.PutUint16(page[base+head+2*position:], uint16(at))
	}
	page[base] = kind
	binary.BigEndian.PutUint16(page[base+3:], uint16(pointers))
	binary.BigEndian.PutUint16(page[base+5:], uint16(at))
	return page
}

// agyDeepen puts levels interior pages, one below the other, above the b-tree
// page root of a store image. The page that was the root is then levels deep.
func agyDeepen(image []byte, pageSize int, root uint32, levels int, index bool) []byte {
	image = bytes.Clone(image)
	number := func() uint32 { return uint32(len(image)/pageSize) + 1 }
	at := int(root-1) * pageSize
	// The old root moves to a new page. On page 1 its b-tree header lies after
	// the database header, and the cells keep their places.
	moved := bytes.Clone(image[at : at+pageSize])
	if root == 1 {
		head := 8
		if moved[100] == swarmAgyTableInterior || moved[100] == swarmAgyIndexInterior {
			head = 12
		}
		pointers := 2 * int(binary.BigEndian.Uint16(moved[103:]))
		copy(moved, moved[100:100+head+pointers])
		clear(moved[head+pointers : 100+head+pointers])
	}
	below := number()
	image = append(image, moved...)
	for level := levels - 1; level >= 0; level-- {
		var cell []byte
		kind := byte(swarmAgyIndexInterior)
		if index {
			// An entry before every checkpoint entry: its left child is not entered.
			entry := agyRecord(5, 0)
			cell = append(agySQLiteVarint(binary.BigEndian.AppendUint32(nil, below), uint64(len(entry))), entry...)
		} else {
			// A table page needs a left child of its own: an empty leaf.
			kind = swarmAgyTableInterior
			cell = agySQLiteVarint(binary.BigEndian.AppendUint32(nil, number()), 0)
			image = append(image, agySharedCells(pageSize, false, swarmAgyTableLeaf, 0, nil, 0)...)
		}
		page := agySharedCells(pageSize, level == 0 && root == 1, kind, 1, cell, below)
		if level > 0 {
			below = number()
			image = append(image, page...)
			continue
		}
		if root == 1 {
			copy(page, image[:100])
		}
		copy(image[at:], page)
	}
	return image
}

type agyFrame struct {
	page   uint32
	data   []byte
	commit uint32 // the database size in pages, on the last frame of a save
	salts  uint64 // 0 for the salts of the log
}

// agyLog frames page images the way SQLite's write-ahead log does on a
// little-endian machine.
func agyLog(pageSize int, frames []agyFrame) []byte {
	return agyOrderedLog(pageSize, frames, false)
}

// agyOrderedLog frames page images with checksums in the byte order that the
// low bit of the magic number names, as SQLite writes them on a machine of
// that order.
func agyOrderedLog(pageSize int, frames []agyFrame, bigEndian bool) []byte {
	const salts = 0x1122334455667788
	var order binary.ByteOrder = binary.LittleEndian
	magic := uint32(0x377f0682)
	if bigEndian {
		order, magic = binary.BigEndian, magic|1
	}
	var first, second uint32
	sum := func(data []byte) {
		for ; len(data) >= 8; data = data[8:] {
			first += order.Uint32(data) + second
			second += order.Uint32(data[4:]) + first
		}
	}
	log := make([]byte, swarmAgyLogHeader)
	binary.BigEndian.PutUint32(log, magic)
	binary.BigEndian.PutUint32(log[4:], 3007000)
	binary.BigEndian.PutUint32(log[8:], uint32(pageSize))
	binary.BigEndian.PutUint64(log[16:], salts)
	sum(log[:24])
	binary.BigEndian.PutUint32(log[24:], first)
	binary.BigEndian.PutUint32(log[28:], second)
	for _, frame := range frames {
		head := make([]byte, swarmAgyLogFrame)
		binary.BigEndian.PutUint32(head, frame.page)
		binary.BigEndian.PutUint32(head[4:], frame.commit)
		binary.BigEndian.PutUint64(head[8:], salts)
		if frame.salts != 0 {
			binary.BigEndian.PutUint64(head[8:], frame.salts)
		}
		sum(head[:8])
		sum(frame.data)
		binary.BigEndian.PutUint32(head[16:], first)
		binary.BigEndian.PutUint32(head[20:], second)
		log = append(append(log, head...), frame.data...)
	}
	return log
}

// agySave frames every page of a database image as one save.
func agySave(image []byte, pageSize int, commit bool) []agyFrame {
	var frames []agyFrame
	for page := 0; page*pageSize < len(image); page++ {
		frames = append(frames, agyFrame{page: uint32(page + 1), data: image[page*pageSize : (page+1)*pageSize]})
	}
	if commit {
		frames[len(frames)-1].commit = uint32(len(frames))
	}
	return frames
}

func agyTime(second int) time.Time {
	return time.Date(2026, 11, 28, 20, 0, second, 123456789, time.UTC)
}

// agyConversation is a store with three requests. The newest took 462,000
// tokens of a 512,000 token limit, after one compaction.
func agyConversation(pageSize, prompt int) agyStore {
	return agyStore{pageSize: pageSize, steps: []agyStep{
		{kind: 14, created: agyTime(0), payload: 300}, {kind: 15, created: agyTime(1), payload: 900}, {kind: 132, created: agyTime(2), payload: 5000},
		{kind: swarmAgyCheckpointStep, created: agyTime(3), payload: 2000}, {kind: 15, created: agyTime(4), payload: 100},
		{kind: 132, created: agyTime(5), payload: 70000}, {kind: 15, created: agyTime(6), payload: 400}, {kind: 132, created: agyTime(7)},
	}, requests: []agyRequest{
		{input: 1000, window: 512000, model: "invented-model-1", steps: []uint64{1}, prompt: 600},
		{input: 900, cacheRead: 400000, window: 512000, model: "invented-model-1", steps: []uint64{4}, prompt: 900},
		{input: 3000, cacheRead: 455000, cacheWrite: 4000, window: 512000, model: "invented-model-1", steps: []uint64{6, 7}, prompt: prompt},
	}}
}

// fixtureAgyWindowStore registers one live Agy session and returns the path
// of its conversation store, which the test writes.
func fixtureAgyWindowStore(t *testing.T, native string) (bindings, proc, path string) {
	t.Helper()
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "antigravity-cli")
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": home, "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-agy", native, root)
	path = filepath.Join(home, "conversations", native+".db")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	return bindings, proc, path
}

// agyCountingReader counts what the reader fetches and keeps every fetch that
// is shorter than the smallest page, each closed by a zero byte.
type agyCountingReader struct {
	io.ReaderAt
	reads *int
	bytes *int64
	parts *[]byte
}

func (reader agyCountingReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := reader.ReaderAt.ReadAt(p, offset)
	*reader.reads++
	*reader.bytes += int64(n)
	if len(p) < 512 {
		*reader.parts = append(append(*reader.parts, p[:n]...), 0)
	}
	return n, err
}

// readAgyStore observes the one fixture session.
func readAgyStore(t *testing.T, bindings, proc string) (swarmWindow, string) {
	t.Helper()
	observed := newTranscriptWindowReader(bindings, proc)(t.Context())
	if observed.Status != "ok" || observed.Sessions != 1 || len(observed.Windows)+len(observed.Unknown) != 1 {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	return observed.Windows["agent-agy"], observed.Unknown["agent-agy"]
}

func TestSwarmWindowAgyStoreAndCache(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	// The client's page size, and four megabytes of prompt in the newest record.
	image := agyConversation(32768, 4<<20).build(t)
	writeSwarmWindowFixture(t, path, string(image))
	reads, fetched, parts := 0, int64(0), []byte(nil)
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return agyCountingReader{file, &reads, &fetched, &parts} },
	})
	observed := read(t.Context())
	got := observed.Windows["agent-agy"]
	if observed.Status != "ok" || observed.Sessions != 1 || len(observed.Unknown) != 0 ||
		got.UsedTokens != 462_000 || got.WindowTokens != 512_000 || !got.NearLimit || got.Model != "invented-model-1" ||
		got.Source != "agy conversation store" || !got.MeasuredAt.Equal(agyTime(6)) ||
		got.Compactions != 1 || got.CompactionsPartial || got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(3)) {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	data, err := json.Marshal(observed)
	if err != nil || strings.Contains(string(data), agyFixtureMarker) {
		t.Fatal("observation leaked store text or failed to marshal")
	}
	// The prompt lies on overflow pages. There the reader fetches field tags
	// and lengths, and no byte of the text between them.
	if len(image) < 4<<20 || fetched > 10*32768 {
		t.Fatalf("read %d bytes in %d reads of a %d byte store", fetched, reads, len(image))
	}
	if len(parts) < 1000 || bytes.Contains(parts, []byte(agyFixtureMarker[:4])) {
		t.Fatalf("%d bytes of short reads hold store text", len(parts))
	}
	cold := reads
	if warm := read(t.Context()); warm.Windows["agent-agy"].UsedTokens != got.UsedTokens || reads != cold {
		t.Fatalf("warm observation = %+v, reads = %d, cold reads = %d", warm, reads, cold)
	}
	// An empty write-ahead log, which SQLite leaves beside a store while any
	// client has it open, is no new state.
	writeSwarmWindowFixture(t, path+"-wal", "")
	if warm := read(t.Context()); warm.Windows["agent-agy"].UsedTokens != got.UsedTokens || reads != cold {
		t.Fatalf("empty log caused %d reads: %+v", reads-cold, warm)
	}

	next := agyConversation(32768, 4000)
	next.steps = append(next.steps, agyStep{kind: 15, created: agyTime(9)})
	next.requests = append(next.requests, agyRequest{input: 500, cacheRead: 9500, window: 256000, steps: []uint64{8}})
	writeSwarmWindowFixture(t, path, string(next.build(t)))
	changed := read(t.Context()).Windows["agent-agy"]
	if reads == cold || changed.UsedTokens != 10_000 || changed.WindowTokens != 256_000 || changed.NearLimit || changed.Model != "" || !changed.MeasuredAt.Equal(agyTime(9)) {
		t.Fatalf("changed store gave %+v after %d reads", changed, reads-cold)
	}
}

func TestSwarmWindowAgyTreeShapes(t *testing.T) {
	for _, page := range [][2]int{{512, 0}, {1024, 0}, {4096, 0}, {4096, 40}, {65536, 0}} {
		for _, perLeaf := range []int{0, 1, 3} {
			pageSize, reserved := page[0], page[1]
			t.Run(fmt.Sprintf("page %d less %d, %d rows a leaf", pageSize, reserved, perLeaf), func(t *testing.T) {
				store := agyStore{pageSize: pageSize, reserved: reserved, perLeaf: perLeaf}
				checkpoints := 0
				for number := 0; number < 60; number++ {
					step := agyStep{kind: 132, created: agyTime(number), payload: 40 * number}
					switch {
					case number%7 == 3:
						step.kind = swarmAgyCheckpointStep
						checkpoints++
					case number%2 == 0:
						step.kind = 15
					}
					store.steps = append(store.steps, step)
				}
				for number := 0; number < 30; number++ {
					store.requests = append(store.requests, agyRequest{input: uint64(100 + number), cacheRead: uint64(1000 * number),
						window: 200000, model: "invented-model-2", steps: []uint64{uint64(2 * number)}, prompt: 50 + 7*number})
				}
				// The newest record with usage carries a long prompt. Failed requests follow it.
				store.requests[29].prompt = 9 * pageSize
				for number := 0; number < 5; number++ {
					store.requests = append(store.requests, agyRequest{failure: "invented failure", prompt: 300})
				}
				bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
				writeSwarmWindowFixture(t, path, string(store.build(t)))
				got, reason := readAgyStore(t, bindings, proc)
				if reason != "" || got.UsedTokens != 129+29000 || got.WindowTokens != 200000 || got.NearLimit || got.Model != "invented-model-2" ||
					!got.MeasuredAt.Equal(agyTime(58)) || got.Compactions != checkpoints || got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(59)) {
					t.Fatalf("window = %+v, reason = %q, want %d compactions", got, reason, checkpoints)
				}
			})
		}
	}
}

func TestSwarmWindowAgyWriteAheadLog(t *testing.T) {
	const pageSize = 4096
	older := agyConversation(pageSize, 30000)
	newer := agyConversation(pageSize, 30000)
	newer.steps = append(newer.steps, agyStep{kind: swarmAgyCheckpointStep, created: agyTime(8)}, agyStep{kind: 15, created: agyTime(9)})
	newer.requests = append(newer.requests, agyRequest{input: 200, cacheRead: 24800, window: 512000, model: "invented-model-1", steps: []uint64{9}, prompt: 20000})
	newest := newer
	newest.requests = append(newest.requests[:len(newest.requests):len(newest.requests)], agyRequest{input: 77, window: 512000, steps: []uint64{9}})
	base, saved, unsaved := older.build(t), newer.build(t), newest.build(t)
	foreign := agySave(unsaved, pageSize, true)
	for position := range foreign {
		foreign[position].salts = 0x0102030405060708
	}
	// A header field that only the header checksum covers.
	broken := agyLog(pageSize, agySave(saved, pageSize, true))
	broken[15] ^= 1
	for _, scenario := range []struct {
		name  string
		store []byte
		log   []byte
		used  int64
	}{
		{"no log", base, nil, 462_000},
		{"a log without a frame", base, agyLog(pageSize, nil), 462_000},
		{"a save in the log", base, agyLog(pageSize, agySave(saved, pageSize, true)), 25_000},
		{"a store that was never checkpointed", nil, agyLog(pageSize, agySave(saved, pageSize, true)), 25_000},
		{"an unfinished save after a save", base, agyLog(pageSize, append(agySave(saved, pageSize, true), agySave(unsaved, pageSize, false)...)), 25_000},
		{"frames of an earlier log after a save", base, agyLog(pageSize, append(agySave(saved, pageSize, true), foreign...)), 25_000},
		{"only an unfinished save", base, agyLog(pageSize, agySave(saved, pageSize, false)), 462_000},
		{"a log with a damaged header", base, broken, 462_000},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			writeSwarmWindowFixture(t, path, string(scenario.store))
			if scenario.log != nil {
				writeSwarmWindowFixture(t, path+"-wal", string(scenario.log))
			}
			got, reason := readAgyStore(t, bindings, proc)
			compactions := 1
			if scenario.used == 25_000 {
				compactions = 2
			}
			if reason != "" || got.UsedTokens != scenario.used || got.WindowTokens != 512000 || got.Compactions != compactions {
				t.Fatalf("window = %+v, reason = %q, want %d tokens", got, reason, scenario.used)
			}
		})
	}

	t.Run("a save after a reading", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(base))
		read := newTranscriptWindowReader(bindings, proc)
		// The store file keeps its size and times. Only the log beside it changes.
		for _, used := range []int64{462_000, 25_000, 462_000} {
			if got := read(t.Context()).Windows["agent-agy"]; got.UsedTokens != used {
				t.Fatalf("window = %+v, want %d tokens", got, used)
			}
			if used == 462_000 {
				writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, agySave(saved, pageSize, true))))
			} else if err := os.Remove(path + "-wal"); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("a save larger than both files", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(base[:2*pageSize]))
		writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, []agyFrame{{page: 1, data: base[:pageSize], commit: uint32(len(base) / pageSize)}})))
		if got, reason := readAgyStore(t, bindings, proc); reason != "Antigravity conversation store could not be read" {
			t.Fatalf("store with missing pages was usable: %+v, %q", got, reason)
		}
	})
	t.Run("a log that is a link", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(base))
		target := filepath.Join(t.TempDir(), "log")
		writeSwarmWindowFixture(t, target, string(agyLog(pageSize, agySave(saved, pageSize, true))))
		if err := os.Symlink(target, path+"-wal"); err != nil {
			t.Fatal(err)
		}
		if got, reason := readAgyStore(t, bindings, proc); reason != "Antigravity write-ahead log could not be opened read-only" {
			t.Fatalf("linked log was usable: %+v, %q", got, reason)
		}
	})
	t.Run("a log file longer than its frames in use", func(t *testing.T) {
		// SQLite starts a log again at the top of its file and keeps the
		// file's length. What an earlier log left there does not count.
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(base))
		writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, agySave(saved, pageSize, true))))
		if err := os.Truncate(path+"-wal", swarmAgyLogHeader+(swarmAgyMaxFrames+900)*(swarmAgyLogFrame+pageSize)); err != nil {
			t.Fatal(err)
		}
		if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 25_000 {
			t.Fatalf("window = %+v, reason = %q, want the save in the log", got, reason)
		}
	})
	t.Run("as many frames in use as the reader indexes, and one more", func(t *testing.T) {
		small := agyConversation(512, 2000).build(t)
		frames := make([]agyFrame, swarmAgyMaxFrames+1)
		for position := range frames {
			frames[position] = agyFrame{page: 1, data: small[:512]}
		}
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(small))
		// No frame ends a save, so the log changes nothing in the reading.
		writeSwarmWindowFixture(t, path+"-wal", string(agyLog(512, frames[:swarmAgyMaxFrames])))
		if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 {
			t.Fatalf("window = %+v, reason = %q, want the store's reading", got, reason)
		}
		writeSwarmWindowFixture(t, path+"-wal", string(agyLog(512, frames)))
		if got, reason := readAgyStore(t, bindings, proc); reason != string(swarmAgyLongLog) {
			t.Fatalf("long log was usable: %+v, %q", got, reason)
		}
	})
}

func TestSwarmWindowAgyUnknownReasons(t *testing.T) {
	const pageSize = 1024
	valid := agyConversation(pageSize, 5000)
	with := func(change func(*agyStore)) []byte {
		store := agyConversation(pageSize, 5000)
		change(&store)
		return store.build(t)
	}
	image := valid.build(t)
	for _, scenario := range []struct {
		name   string
		store  []byte
		reason string
	}{
		{"not a database", []byte(strings.Repeat(agyFixtureMarker, 400)), string(swarmAgyNotSQLite)},
		{"a file shorter than a header", []byte("SQLite format 3\x00"), string(swarmAgyNotSQLite)},
		{"a database in another text encoding", func() []byte {
			other := bytes.Clone(image)
			binary.BigEndian.PutUint32(other[56:], 2)
			return other
		}(), string(swarmAgyNotSQLite)},
		{"generation columns in another order", with(func(store *agyStore) {
			store.generationSQL = "CREATE TABLE `gen_metadata` (`idx` integer,`size` integer NOT NULL DEFAULT 0,`data` blob,PRIMARY KEY (`idx`))"
		}), string(swarmAgyBadSchema)},
		{"steps keyed by another column", with(func(store *agyStore) {
			store.stepSQL = strings.Replace(agyFixtureStepSQL, "PRIMARY KEY (`idx`)", "PRIMARY KEY (`status`)", 1)
		}), string(swarmAgyBadSchema)},
		{"no request", with(func(store *agyStore) { store.requests = nil }), string(swarmAgyNoRequest)},
		{"only requests the model did not count", with(func(store *agyStore) {
			store.requests = []agyRequest{{failure: "invented failure", prompt: 100}, {failure: "invented failure", window: 512000, steps: []uint64{1}}}
		}), string(swarmAgyNoRequest)},
		{"a request that names no step", with(func(store *agyStore) {
			store.requests = []agyRequest{{input: 900, window: 512000}}
		}), string(swarmAgyNoRequest)},
		{"a request whose step the store does not hold", with(func(store *agyStore) {
			store.requests = []agyRequest{{input: 900, window: 512000, steps: []uint64{99}}}
		}), string(swarmAgyNoRequest)},
		{"a request whose step has no time", with(func(store *agyStore) {
			store.steps[6].created = time.Time{}
			store.requests = store.requests[2:]
		}), string(swarmAgyNoRequest)},
		{"usage counters in another encoding", with(func(store *agyStore) {
			store.requests[2].raw = agyBytes(1, agyBytes(4, agyBytes(2, []byte("900"))), agyBytes(9, agyBytes(10, agyNumber(4, 512000))))
		}), string(swarmAgyBadRecord)},
		{"a token count past the largest number", with(func(store *agyStore) {
			store.requests[2].input = 1 << 63
		}), string(swarmAgyBadRecord)},
		{"token counts whose sum of two is past the largest number", with(func(store *agyStore) {
			store.requests[2].input = 1<<63 - 1
		}), string(swarmAgyBadRecord)},
		{"token counts whose sum of three is past the largest number", with(func(store *agyStore) {
			store.requests[2].input, store.requests[2].cacheRead = 1<<63-5000, 2000
		}), string(swarmAgyBadRecord)},
		{"a record that ends inside a field", with(func(store *agyStore) {
			store.requests[2].raw = append(agyBytes(1, agyBytes(4, agyNumber(2, 900))), 0x12, 0x7f, 'x')
		}), string(swarmAgyBadRecord)},
		{"a record with a group field", with(func(store *agyStore) {
			store.requests[2].raw = []byte{0x0b, 0x0c}
		}), string(swarmAgyBadRecord)},
		{"a store cut short", image[:len(image)-3*pageSize], string(swarmAgyBadPage)},
		{"a page of another kind", func() []byte {
			other := bytes.Clone(image)
			other[3*pageSize] = 0x07
			return other
		}(), string(swarmAgyBadPage)},
		{"an interior page without a cell", func() []byte {
			// Page 4 is the root of the generation table, with one row on each leaf.
			other := with(func(store *agyStore) { store.perLeaf = 1 })
			if other[3*pageSize] != swarmAgyTableInterior || binary.BigEndian.Uint16(other[3*pageSize+3:]) != 2 {
				t.Fatal("fixture has no interior root for its generations")
			}
			binary.BigEndian.PutUint16(other[3*pageSize+3:], 0)
			return other
		}(), string(swarmAgyBadPage)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			writeSwarmWindowFixture(t, path, string(scenario.store))
			if got, reason := readAgyStore(t, bindings, proc); reason != scenario.reason {
				t.Fatalf("window = %+v, reason = %q, want %q", got, reason, scenario.reason)
			}
		})
	}

	t.Run("no store", func(t *testing.T) {
		bindings, proc, _ := fixtureAgyWindowStore(t, agyFixtureNative)
		if got, reason := readAgyStore(t, bindings, proc); reason != "Antigravity has no conversation store for this session" {
			t.Fatalf("window = %+v, reason = %q", got, reason)
		}
	})
	t.Run("a session ID that is no conversation ID", func(t *testing.T) {
		// The store lies where the ID would lead, outside the conversations directory.
		bindings, proc, path := fixtureAgyWindowStore(t, "../"+agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(image))
		if got, reason := readAgyStore(t, bindings, proc); reason != "Session transcript could not be resolved" {
			t.Fatalf("window = %+v, reason = %q", got, reason)
		}
	})
	t.Run("a store that is a link", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		target := filepath.Join(t.TempDir(), "store")
		writeSwarmWindowFixture(t, target, string(image))
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if got, reason := readAgyStore(t, bindings, proc); reason != "Session transcript could not be opened read-only" {
			t.Fatalf("linked store was usable: %+v, %q", got, reason)
		}
	})
	t.Run("a store without a recorded limit", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(with(func(store *agyStore) { store.requests[2].window = 0 })))
		if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 || got.WindowTokens != 0 || got.WindowSource != "" || got.NearLimit {
			t.Fatalf("window = %+v, reason = %q, want tokens without a limit", got, reason)
		}
	})
	t.Run("a rollback journal", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(with(func(store *agyStore) { store.legacy = true })))
		if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 {
			t.Fatalf("window = %+v, reason = %q", got, reason)
		}
		// The refusal is not kept: a journal can go away while the store keeps its size and times.
		read := newTranscriptWindowReader(bindings, proc)
		writeSwarmWindowFixture(t, path+"-journal", "invented journal")
		if observed := read(t.Context()); observed.Unknown["agent-agy"] != string(swarmAgyUnfinished) {
			t.Fatalf("store with a journal was usable: %+v", observed)
		}
		if err := os.Remove(path + "-journal"); err != nil {
			t.Fatal(err)
		}
		if observed := read(t.Context()); observed.Windows["agent-agy"].UsedTokens != 462_000 {
			t.Fatalf("refusal outlived the journal: %+v", observed)
		}
	})
	t.Run("more fetches than one reading may make", func(t *testing.T) {
		// 70,000 two-byte fields on overflow pages: few bytes, one fetch each.
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(with(func(store *agyStore) {
			store.requests[2].raw = bytes.Join([][]byte{agyBytes(1, bytes.Repeat(agyNumber(7, 1), 70000), agyBytes(4, agyNumber(2, 900))), agyBytes(2, []byte{6})}, nil)
		})))
		if got, reason := readAgyStore(t, bindings, proc); reason != string(swarmAgyTooLarge) {
			t.Fatalf("window = %+v, reason = %q", got, reason)
		}
	})
	t.Run("more pages than one reading may fetch", func(t *testing.T) {
		store := agyStore{pageSize: 65536, perLeaf: 1, steps: []agyStep{{kind: 15, created: agyTime(1)}}}
		for number := 0; number <= swarmAgyMaxFailed; number++ {
			store.requests = append(store.requests, agyRequest{failure: "invented failure"})
		}
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(store.build(t)))
		if got, reason := readAgyStore(t, bindings, proc); reason != string(swarmAgyTooLarge) {
			t.Fatalf("window = %+v, reason = %q", got, reason)
		}
	})
}

func TestSwarmWindowAgyDefaultHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-agy", agyFixtureNative, root)
	path := filepath.Join(root, ".gemini", "antigravity-cli", "conversations", agyFixtureNative+".db")
	writeSwarmWindowFixture(t, path, string(agyConversation(4096, 3000).build(t)))
	if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 {
		t.Fatalf("window = %+v, reason = %q", got, reason)
	}
}

// agyChangingReader changes the store under the reader, as a checkpoint does.
type agyChangingReader struct {
	io.ReaderAt
	change func()
}

func (reader agyChangingReader) ReadAt(p []byte, offset int64) (int, error) {
	reader.change()
	return reader.ReaderAt.ReadAt(p, offset)
}

func TestSwarmWindowAgyStoreChangedWhileRead(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	older := agyConversation(4096, 9000)
	newer := agyConversation(4096, 9000)
	newer.steps = append(newer.steps, agyStep{kind: 15, created: agyTime(9)})
	newer.requests = append(newer.requests, agyRequest{input: 500, cacheRead: 9500, window: 512000, steps: []uint64{8}})
	writeSwarmWindowFixture(t, path, string(older.build(t)))
	changes, limit := 0, 1
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyChangingReader{file, func() {
				if changes++; changes <= limit {
					// The same file, rewritten in place, and then given another time on every read.
					if changes == 1 {
						writeSwarmWindowFixture(t, path, string(newer.build(t)))
					}
					stamp := agyTime(changes)
					if err := os.Chtimes(path, stamp, stamp); err != nil {
						t.Fatal(err)
					}
				}
			}}
		},
	})
	// One save overlaps the first pass. The second pass reads the saved state.
	if got := read(t.Context()); got.Windows["agent-agy"].UsedTokens != 10_000 {
		t.Fatalf("reading across a save: %+v", got)
	}
	// A store that changes under every pass gives no reading and none is kept.
	writeSwarmWindowFixture(t, path, string(older.build(t)))
	changes, limit = 0, 1<<30
	if got := read(t.Context()); len(got.Windows) != 0 || got.Unknown["agent-agy"] != "Antigravity conversation store changed while it was read" {
		t.Fatalf("reading of a store that never settled: %+v", got)
	}
	limit = 0
	if got := read(t.Context()); got.Windows["agent-agy"].UsedTokens != 10_000 {
		t.Fatalf("reading after the store settled: %+v", got)
	}
}

func agySQLiteProgram(t *testing.T, path string, script string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "sqlite3", "-batch", "-bail", path)
	command.Stdin = strings.NewReader(script)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("sqlite3: %v: %s", err, output)
	}
	return string(output)
}

// The hand-written fixtures are checked with SQLite itself, so that the reader
// is not only tested against this file's own idea of the format.
func TestSwarmWindowAgyFixtureIsSQLite(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	const query = "PRAGMA integrity_check; SELECT count(*), max(idx) FROM gen_metadata; SELECT count(*) FROM steps WHERE step_type=23; SELECT sum(length(step_payload)) FROM steps;\n"
	for _, page := range [][2]int{{512, 0}, {4096, 0}, {4096, 40}, {32768, 0}, {65536, 0}} {
		for _, perLeaf := range []int{0, 2} {
			pageSize := page[0]
			store := agyConversation(pageSize, 10*pageSize)
			store.perLeaf, store.reserved = perLeaf, page[1]
			for number := 8; number < 40; number++ {
				store.steps = append(store.steps, agyStep{kind: 15 + 8*(number%2), created: agyTime(number), payload: 3 * number})
				store.requests = append(store.requests, agyRequest{input: uint64(number), window: 512000, steps: []uint64{uint64(number)}, prompt: 11 * number})
			}
			checkpoints, payload := 0, 0
			for _, step := range store.steps {
				payload += step.payload
				if step.kind == swarmAgyCheckpointStep {
					checkpoints++
				}
			}
			path := filepath.Join(t.TempDir(), "fixture.db")
			writeSwarmWindowFixture(t, path, string(store.build(t)))
			want := fmt.Sprintf("ok\n%d|%d\n%d\n%d\n", len(store.requests), len(store.requests)-1, checkpoints, payload)
			if got := agySQLiteProgram(t, path, query); checkpoints != 17 || got != want {
				t.Fatalf("page size %d, %d rows a leaf: sqlite3 reads the fixture as %q, want %q", pageSize, perLeaf, got, want)
			}
		}
	}
	// SQLite must find the save that the fixture log holds, and no more.
	older, newer := agyConversation(4096, 30000), agyConversation(4096, 30000)
	newer.requests = append(newer.requests, agyRequest{input: 200, window: 512000, steps: []uint64{6}})
	unsaved := newer
	unsaved.requests = append(unsaved.requests[:4:4], agyRequest{input: 300, window: 512000, steps: []uint64{6}})
	path := filepath.Join(t.TempDir(), "fixture.db")
	writeSwarmWindowFixture(t, path, string(older.build(t)))
	writeSwarmWindowFixture(t, path+"-wal", string(agyLog(4096, append(agySave(newer.build(t), 4096, true), agySave(unsaved.build(t), 4096, false)...))))
	if got := agySQLiteProgram(t, path, "PRAGMA integrity_check; SELECT count(*) FROM gen_metadata;\n"); got != "ok\n4\n" {
		t.Fatalf("sqlite3 reads the fixture log as %q", got)
	}
}

// A store that SQLite wrote, with the client's schema, page size and journal
// mode, rows rewritten in place as the client rewrites them, and a save that
// was not checkpointed.
func TestSwarmWindowAgyReadsStoreWrittenBySQLite(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	blob := func(data []byte) string { return "X'" + hex.EncodeToString(data) + "'" }
	var script strings.Builder
	script.WriteString("PRAGMA page_size=32768;\nPRAGMA journal_mode=WAL;\nPRAGMA wal_autocheckpoint=0;\n")
	fmt.Fprintf(&script, "%s;\n%s;\n%s;\nCREATE INDEX `idx_steps_status` ON `steps`(`status`);\n", agyFixtureStepSQL, swarmAgyStepTypeIndex, agyFixtureGenerationSQL)
	request := func(number int, prompt int) agyRequest {
		return agyRequest{input: uint64(1000 + number), cacheRead: uint64(700 * number), window: 512000, model: "invented-model-3", steps: []uint64{uint64(3 * number)}, prompt: prompt}
	}
	save := func(number int) {
		script.WriteString("BEGIN;\n")
		for step, kind := range []int{15, 132, 132} {
			if (number%40 == 39 || number == 125) && step == 2 {
				kind = swarmAgyCheckpointStep
			}
			row := agyStep{kind: kind, created: agyTime(3*number + step), payload: 500 + 97*number%4000}
			fmt.Fprintf(&script, "INSERT INTO steps(idx,step_type,status,metadata,step_payload) VALUES(%d,%d,3,%s,%s);\n",
				3*number+step, kind, blob(row.metadata()), blob(agyText(row.payload)))
		}
		// The newest record keeps its prompt, which every twelfth time needs
		// overflow pages. The record before it is cut down.
		prompt := 3000
		if number%12 == 11 {
			prompt = 90000
		}
		fmt.Fprintf(&script, "INSERT INTO gen_metadata(idx,data) VALUES(%d,%s);\n", number, blob(request(number, prompt).encode()))
		if number > 0 {
			fmt.Fprintf(&script, "UPDATE gen_metadata SET data=%s WHERE idx=%d;\n", blob(request(number-1, 600).encode()), number-1)
		}
		script.WriteString("COMMIT;\n")
	}
	for number := 0; number < 120; number++ {
		save(number)
	}
	script.WriteString("PRAGMA wal_checkpoint(TRUNCATE);\n.dbconfig no_ckpt_on_close on\n")
	for number := 120; number < 132; number++ {
		save(number)
	}
	agySQLiteProgram(t, path, script.String())
	log, err := os.Stat(path + "-wal")
	if err != nil || log.Size() <= swarmAgyLogHeader {
		t.Fatalf("sqlite3 left no write-ahead log to read: %v", err)
	}
	if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 1131+700*131 || got.WindowTokens != 512000 ||
		got.Model != "invented-model-3" || !got.MeasuredAt.Equal(agyTime(3*131)) || got.Compactions != 4 ||
		got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(3*125+2)) {
		t.Fatalf("store with a log: window = %+v, reason = %q", got, reason)
	}
	// Without the log the store is the state of the last checkpoint.
	if err := os.Remove(path + "-wal"); err != nil {
		t.Fatal(err)
	}
	os.Remove(path + "-shm")
	if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 1119+700*119 || !got.MeasuredAt.Equal(agyTime(3*119)) ||
		got.Compactions != 3 || got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(3*119+2)) {
		t.Fatalf("checkpointed store: window = %+v, reason = %q", got, reason)
	}
}

// A b-tree page has one parent. Pages that name each other, or one cell under
// many cell pointers, must end a reading at once and not multiply its work.
func TestSwarmWindowAgySharedPages(t *testing.T) {
	read := func(t *testing.T, image []byte) string {
		t.Helper()
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(image))
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		observed := newTranscriptWindowReader(bindings, proc)(ctx)
		if ctx.Err() != nil || observed.Status != "ok" || len(observed.Windows) != 0 {
			t.Fatalf("reading did not end with a refusal inside its deadline: %+v", observed)
		}
		return observed.Unknown["agent-agy"]
	}
	t.Run("table pages", func(t *testing.T) {
		// Four pages of 32 KiB. Each of three interior pages has 600 cell
		// pointers to one cell, whose child is the next page.
		const pageSize = 32768
		var image []byte
		for page := uint32(1); page <= 3; page++ {
			cell := agySQLiteVarint(binary.BigEndian.AppendUint32(nil, page+1), 1)
			image = append(image, agySharedCells(pageSize, page == 1, swarmAgyTableInterior, 600, cell, page+1)...)
		}
		image = append(image, agySharedCells(pageSize, false, swarmAgyTableLeaf, 0, nil, 0)...)
		agyHeader(image, pageSize, 0, 4)
		if reason := read(t, image); reason != string(swarmAgyBadPage) {
			t.Fatalf("reason = %q", reason)
		}
	})
	const pageSize = 4096
	entry := agyRecord(swarmAgyCheckpointStep, 3)
	t.Run("index pages", func(t *testing.T) {
		image := agyConversation(pageSize, 3000).build(t)
		pages := uint32(len(image) / pageSize)
		cell := func(child uint32) []byte {
			return append(agySQLiteVarint(binary.BigEndian.AppendUint32(nil, child), uint64(len(entry))), entry...)
		}
		// Page 3 is the root of the index on the step type.
		copy(image[2*pageSize:], agySharedCells(pageSize, false, swarmAgyIndexInterior, 600, cell(pages+1), pages+1))
		image = append(image, agySharedCells(pageSize, false, swarmAgyIndexInterior, 600, cell(pages+2), pages+2)...)
		image = append(image, agySharedCells(pageSize, false, swarmAgyIndexLeaf, 0, nil, 0)...)
		if reason := read(t, image); reason != string(swarmAgyBadPage) {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("one index entry under many cell pointers", func(t *testing.T) {
		image := agyConversation(pageSize, 3000).build(t)
		cell := append(agySQLiteVarint(nil, uint64(len(entry))), entry...)
		copy(image[2*pageSize:], agySharedCells(pageSize, false, swarmAgyIndexLeaf, 500, cell, 0))
		if reason := read(t, image); reason != string(swarmAgyBadPage) {
			t.Fatalf("reason = %q", reason)
		}
	})
}

func TestSwarmWindowAgyDepthLimit(t *testing.T) {
	const pageSize = 4096
	image := agyConversation(pageSize, 3000).build(t)
	for _, scenario := range []struct {
		name  string
		root  uint32
		index bool
	}{{"the schema table", 1, false}, {"the index on the step type", 3, true}} {
		for _, levels := range []int{swarmAgyMaxDepth, swarmAgyMaxDepth + 1} {
			t.Run(fmt.Sprintf("%s %d pages down", scenario.name, levels), func(t *testing.T) {
				bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
				writeSwarmWindowFixture(t, path, string(agyDeepen(image, pageSize, scenario.root, levels, scenario.index)))
				got, reason := readAgyStore(t, bindings, proc)
				if levels == swarmAgyMaxDepth && (reason != "" || got.UsedTokens != 462_000 || got.Compactions != 1) {
					t.Fatalf("tree at the depth limit: window = %+v, reason = %q", got, reason)
				}
				if levels > swarmAgyMaxDepth && reason != string(swarmAgyBadPage) {
					t.Fatalf("tree past the depth limit: window = %+v, reason = %q", got, reason)
				}
			})
		}
	}
}

func TestSwarmWindowAgyNearLimit(t *testing.T) {
	for _, scenario := range []struct {
		used, window uint64
		near         bool
	}{
		{460_800, 512_000, true},  // exactly 90%
		{460_799, 512_000, false}, // one token below
		{180_005, 200_005, true},  // a tenth of 200,005 is counted as 20,000
		{180_004, 200_005, false},
		{600_000, 512_000, true}, // past the limit, before the client compacts
		{600_000, 0, false},      // no limit recorded
	} {
		store := agyConversation(4096, 2000)
		store.requests[2] = agyRequest{input: 800, cacheRead: scenario.used - 800, window: scenario.window, steps: []uint64{6}}
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(store.build(t)))
		if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != int64(scenario.used) ||
			got.WindowTokens != int64(scenario.window) || (got.WindowSource == swarmWindowSourceSession) != (scenario.window > 0) || got.NearLimit != scenario.near {
			t.Fatalf("%d of %d tokens: window = %+v, reason = %q, want near limit %v", scenario.used, scenario.window, got, reason, scenario.near)
		}
	}
}

// The model name is the one text that the reader takes out of a store.
func TestSwarmWindowAgyModelName(t *testing.T) {
	const pageSize = 4096
	read := func(t *testing.T, model string) (swarmWindow, int64, string) {
		t.Helper()
		store := agyConversation(pageSize, 2000)
		store.requests[2].model = model
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(store.build(t)))
		reads, fetched, parts := 0, int64(0), []byte(nil)
		observed := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
			open: openSwarmTranscript, stat: (*os.File).Stat,
			reader: func(file *os.File) io.ReaderAt { return agyCountingReader{file, &reads, &fetched, &parts} },
		})(t.Context())
		data, err := json.Marshal(observed)
		if err != nil || observed.Windows["agent-agy"].UsedTokens != 462_000 {
			t.Fatalf("observation = %+v, error = %v", observed, err)
		}
		return observed.Windows["agent-agy"], fetched, string(data)
	}
	longest := "m" + strings.Repeat("-", 94) + "m"
	named, cost, _ := read(t, longest)
	if len(longest) != 96 || named.Model != longest {
		t.Fatalf("a model ID of 96 bytes was not taken: %+v", named)
	}
	for _, text := range []string{longest + "m", "invented model", "invented\nmodel", "-invented", agyFixtureMarker + " as said in an invented message", string(agyText(60000))} {
		got, fetched, data := read(t, text)
		if got.Model != "" || strings.Contains(data, "invented") || strings.Contains(data, agyFixtureMarker) {
			t.Fatalf("%d bytes of text left the reader as a model name: %+v", len(text), got)
		}
		// Text that cannot be a model ID is not fetched either.
		if fetched > cost+pageSize {
			t.Fatalf("a model field of %d bytes cost %d bytes to read, and one of 96 bytes cost %d", len(text), fetched, cost)
		}
	}
}

func TestSwarmWindowAgyUnpackedStepIndices(t *testing.T) {
	store := agyConversation(4096, 2000)
	store.requests[2].unpacked = true
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(store.build(t)))
	if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 || !got.MeasuredAt.Equal(agyTime(6)) {
		t.Fatalf("window = %+v, reason = %q", got, reason)
	}
}

func TestSwarmWindowAgyChecksOwners(t *testing.T) {
	const pageSize = 4096
	image := agyConversation(pageSize, 3000).build(t)
	for suffix, reason := range map[string]string{
		".db":     "Session transcript is not owned by this user",
		".db-wal": "Antigravity write-ahead log is not a regular file of this user",
	} {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(image))
		writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, agySave(image, pageSize, true))))
		stats := 0
		observed := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
			open: openSwarmTranscript,
			stat: func(file *os.File) (os.FileInfo, error) {
				info, err := file.Stat()
				if err != nil || !strings.HasSuffix(file.Name(), suffix) {
					return info, err
				}
				stats++
				altered := *info.Sys().(*syscall.Stat_t)
				altered.Uid++
				return swarmFileInfoWithOwner{info, altered}, nil
			},
		})(t.Context())
		if stats == 0 || len(observed.Windows) != 0 || observed.Unknown["agent-agy"] != reason {
			t.Fatalf("a %s file of another user was usable after %d checks: %+v", suffix, stats, observed)
		}
	}
}

func TestSwarmWindowAgyKeepsRefusals(t *testing.T) {
	store := agyConversation(4096, 2000)
	store.requests = store.requests[:0]
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(store.build(t)))
	reads, fetched, parts := 0, int64(0), []byte(nil)
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return agyCountingReader{file, &reads, &fetched, &parts} },
	})
	first := read(t.Context())
	cold := reads
	second := read(t.Context())
	if cold == 0 || reads != cold || first.Unknown["agent-agy"] != string(swarmAgyNoRequest) || second.Unknown["agent-agy"] != string(swarmAgyNoRequest) {
		t.Fatalf("a refusal was read again: %d reads, then %d: %+v", cold, reads-cold, second)
	}
}

func TestSwarmWindowAgyLooksBackOverFailedRequests(t *testing.T) {
	for _, failed := range []int{swarmAgyMaxFailed, swarmAgyMaxFailed + 1} {
		store := agyConversation(4096, 2000)
		for range failed {
			store.requests = append(store.requests, agyRequest{failure: "invented failure"})
		}
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(store.build(t)))
		got, reason := readAgyStore(t, bindings, proc)
		if failed == swarmAgyMaxFailed && (reason != "" || got.UsedTokens != 462_000) {
			t.Fatalf("%d failed requests after a counted one: window = %+v, reason = %q", failed, got, reason)
		}
		if failed > swarmAgyMaxFailed && reason != string(swarmAgyNoRequest) {
			t.Fatalf("%d failed requests after a counted one: window = %+v, reason = %q", failed, got, reason)
		}
	}
}

func TestSwarmWindowAgyContextCanceled(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(agyConversation(4096, 9000).build(t)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyChangingReader{file, func() {
				if reads++; reads == 3 {
					cancel()
				}
			}}
		},
	})
	if got := read(ctx); len(got.Windows) != 0 || got.Unknown["agent-agy"] != "Context read canceled" || reads > 3 {
		t.Fatalf("canceled reading made %d reads: %+v", reads, got)
	}
	// A canceled reading is not kept.
	if got := read(t.Context()); got.Windows["agent-agy"].UsedTokens != 462_000 {
		t.Fatalf("reading after a canceled one: %+v", got)
	}
}

// Work on pages that a reading already holds needs no fetch. It must still
// end with the read budget and with the context.
func TestSwarmWindowAgyChargesHeldPages(t *testing.T) {
	image := agyConversation(4096, 2000).build(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reading := swarmAgyReading{ctx: ctx, store: bytes.NewReader(image), storeSize: int64(len(image)), budget: swarmAgyReadLimit, held: make(map[uint32][]byte)}
	if err := reading.open(); err != nil {
		t.Fatal(err)
	}
	generations, _, _, err := reading.schema()
	if err != nil {
		t.Fatal(err)
	}
	lookup := func() error {
		record, err := reading.row(generations, 0)
		if err == nil && record == nil {
			t.Fatal("fixture has no first request")
		}
		return err
	}
	if err := lookup(); err != nil {
		t.Fatal(err)
	}
	// The second lookup fetches nothing. Each page on its way is charged.
	held, before := len(reading.held), reading.budget
	err = lookup()
	if charged := before - reading.budget; err != nil || len(reading.held) != held ||
		charged < swarmAgyReadCost || charged%swarmAgyReadCost != 0 || charged > swarmAgyReadCost*(swarmAgyMaxDepth+1) {
		t.Fatalf("second lookup: error %v, %d pages held after %d, %d bytes charged", err, len(reading.held), held, charged)
	}
	reading.budget = swarmAgyReadCost - 1
	if err := lookup(); err != swarmAgyTooLarge {
		t.Fatalf("lookup on held pages past the budget: %v", err)
	}
	reading.budget = swarmAgyReadLimit
	cancel()
	if err := lookup(); err != context.Canceled {
		t.Fatalf("lookup on held pages after cancel: %v", err)
	}
}

// os.Root follows a link whose target is inside the root.
func TestSwarmWindowAgyRefusesLinksInsideTheDirectory(t *testing.T) {
	const pageSize = 4096
	image := agyConversation(pageSize, 3000).build(t)
	t.Run("the store", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, filepath.Join(filepath.Dir(path), "1d5c2f6e-8a41-4c1b-9e57-3f2a6b7c8d90.db"), string(image))
		if err := os.Symlink("1d5c2f6e-8a41-4c1b-9e57-3f2a6b7c8d90.db", path); err != nil {
			t.Fatal(err)
		}
		if got, reason := readAgyStore(t, bindings, proc); reason != "Session transcript could not be opened read-only" {
			t.Fatalf("store of another conversation was read through a link: %+v, %q", got, reason)
		}
	})
	t.Run("the log", func(t *testing.T) {
		bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
		writeSwarmWindowFixture(t, path, string(image))
		writeSwarmWindowFixture(t, filepath.Join(filepath.Dir(path), "another-log"), string(agyLog(pageSize, agySave(image, pageSize, true))))
		if err := os.Symlink("another-log", path+"-wal"); err != nil {
			t.Fatal(err)
		}
		if got, reason := readAgyStore(t, bindings, proc); reason != "Antigravity write-ahead log could not be opened read-only" {
			t.Fatalf("log of another store was read through a link: %+v, %q", got, reason)
		}
	})
}

// The client removes the log when it closes a store. A later attempt must not
// lay that earlier log over the store as it is then.
func TestSwarmWindowAgyOpensTheLogForEachAttempt(t *testing.T) {
	const pageSize = 4096
	first := agyConversation(pageSize, 9000)
	saved, later := first, first
	saved.requests = append(saved.requests[:3:3], agyRequest{input: 200, cacheRead: 24800, window: 512000, steps: []uint64{6}})
	later.requests = append(later.requests[:3:3], agyRequest{input: 500, cacheRead: 9500, window: 512000, steps: []uint64{6}})
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(first.build(t)))
	writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, agySave(saved.build(t), pageSize, true))))
	changes := 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyChangingReader{file, func() {
				if changes++; changes == 1 {
					if err := os.Remove(path + "-wal"); err != nil {
						t.Fatal(err)
					}
					writeSwarmWindowFixture(t, path, string(later.build(t)))
				}
			}}
		},
	})
	if got := read(t.Context()); got.Windows["agent-agy"].UsedTokens != 10_000 {
		t.Fatalf("reading after the client removed its log: %+v", got)
	}
}

func TestSwarmWindowAgyStoreReplacedWhileRead(t *testing.T) {
	const pageSize = 4096
	older := agyConversation(pageSize, 9000)
	newer := older
	newer.requests = append(newer.requests[:3:3], agyRequest{input: 500, cacheRead: 9500, window: 512000, steps: []uint64{6}})
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(older.build(t)))
	changes := 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyChangingReader{file, func() {
				if changes++; changes == 1 {
					// Another file takes the name. The opened file stays as it was.
					writeSwarmWindowFixture(t, path+".next", string(newer.build(t)))
					if err := os.Rename(path+".next", path); err != nil {
						t.Fatal(err)
					}
				}
			}}
		},
	})
	if got := read(t.Context()); len(got.Windows) != 0 || got.Unknown["agent-agy"] != "Antigravity conversation store changed while it was read" {
		t.Fatalf("reading of a store whose name went to another file: %+v", got)
	}
	if got := read(t.Context()); got.Windows["agent-agy"].UsedTokens != 10_000 {
		t.Fatalf("reading of the file that has the name: %+v", got)
	}
}

// SQLite takes a negative row key. Checkpoint steps with such keys are
// counted like any others, and the newest of them gives the time.
func TestSwarmWindowAgyNegativeStepKeys(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	// Row keys -5 to 2: checkpoints at -5 and -3, requests at steps 0 and 2.
	store := agyStore{pageSize: 4096, firstStep: -5, steps: []agyStep{
		{kind: swarmAgyCheckpointStep, created: agyTime(0), payload: 200}, {kind: 14, created: agyTime(1)},
		{kind: swarmAgyCheckpointStep, created: agyTime(2), payload: 100}, {kind: 132, created: agyTime(3)}, {kind: 15, created: agyTime(4)},
		{kind: 15, created: agyTime(5)}, {kind: 132, created: agyTime(6)}, {kind: 15, created: agyTime(7)},
	}, requests: []agyRequest{
		{input: 1000, window: 512000, model: "invented-model-1", steps: []uint64{0}, prompt: 600},
		{input: 3000, cacheRead: 455000, cacheWrite: 4000, window: 512000, model: "invented-model-1", steps: []uint64{2}, prompt: 900},
	}}
	writeSwarmWindowFixture(t, path, string(store.build(t)))
	got, reason := readAgyStore(t, bindings, proc)
	if reason != "" || got.UsedTokens != 462_000 || !got.MeasuredAt.Equal(agyTime(7)) ||
		got.Compactions != 2 || got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(2)) {
		t.Fatalf("checkpoint steps with negative row keys: %+v, reason %q", got, reason)
	}
}

// The client can replace its log between the open and the check of the name.
// That reading is taken again; the session does not show unknown for a cycle.
func TestSwarmWindowAgyLogReplacedDuringOpen(t *testing.T) {
	const pageSize = 4096
	first := agyConversation(pageSize, 9000)
	saved := first
	saved.requests = append(saved.requests[:3:3], agyRequest{input: 200, cacheRead: 24800, window: 512000, steps: []uint64{6}})
	for name, test := range map[string]struct {
		log  bool
		want int64
	}{"the log is gone": {false, 462_000}, "another log has the name": {true, 25_000}} {
		t.Run(name, func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			writeSwarmWindowFixture(t, path, string(first.build(t)))
			if test.log {
				writeSwarmWindowFixture(t, path+"-wal", string(agyLog(pageSize, agySave(saved.build(t), pageSize, true))))
			}
			logs := 0
			read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
				open: func(root *os.Root, name string) (*os.File, error) {
					if strings.HasSuffix(name, "-wal") {
						if logs++; logs == 1 {
							return nil, errSwarmTranscriptLink
						}
					}
					return openSwarmTranscript(root, name)
				},
				stat: (*os.File).Stat,
			})
			observed := read(t.Context())
			if got := observed.Windows["agent-agy"]; got.UsedTokens != test.want || len(observed.Unknown) != 0 || logs != 2 {
				t.Fatalf("a log replaced during its open: %+v after %d opens of the log", observed, logs)
			}
		})
	}
}

// A context limit that is not a positive 32-bit count leaves the window
// unknown; the tokens are still shown.
func TestSwarmWindowAgyLimitAboveThirtyTwoBits(t *testing.T) {
	for _, test := range []struct {
		limit uint64
		want  int64
	}{{1<<31 - 1, 1<<31 - 1}, {1 << 31, 0}, {1 << 32, 0}} {
		t.Run(fmt.Sprint(test.limit), func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			store := agyConversation(4096, 3000)
			store.requests[2].window = test.limit
			writeSwarmWindowFixture(t, path, string(store.build(t)))
			if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 || got.WindowTokens != test.want {
				t.Fatalf("window = %+v, reason = %q, want limit %d", got, reason, test.want)
			}
		})
	}
}

// A step time is a protobuf Timestamp: seconds up to the end of the year 9999
// and nanoseconds below one second. A request whose step time is outside that
// range has no time, and the reading looks back past it.
func TestSwarmWindowAgyStepTimeBounds(t *testing.T) {
	timestamp := func(seconds, nanos uint64) []byte {
		return bytes.Join([][]byte{agyBytes(1, agyNumber(1, seconds), agyNumber(2, nanos)), agyNumber(3, 2)}, nil)
	}
	last := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, test := range []struct {
		name string
		meta []byte
		want time.Time
	}{
		{"the last second of the year 9999", timestamp(uint64(last.Unix()), 999999999), last.Add(999999999)},
		{"the first second of the year 10000", timestamp(uint64(last.Unix())+1, 0), time.Time{}},
		{"seconds past the largest signed number", timestamp(1<<63, 0), time.Time{}},
		{"a whole second of nanoseconds", timestamp(uint64(agyTime(6).Unix()), 1e9), time.Time{}},
		{"no seconds", timestamp(0, 5), time.Time{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			store := agyConversation(4096, 3000)
			store.steps[6].meta = test.meta
			store.requests = store.requests[2:]
			writeSwarmWindowFixture(t, path, string(store.build(t)))
			got, reason := readAgyStore(t, bindings, proc)
			if test.want.IsZero() {
				if reason != string(swarmAgyNoRequest) {
					t.Fatalf("window = %+v, reason = %q, want a step without a time", got, reason)
				}
				return
			}
			if reason != "" || !got.MeasuredAt.Equal(test.want) {
				t.Fatalf("window = %+v, reason = %q, want time %v", got, reason, test.want)
			}
		})
	}
}

// SQLite keeps one page size for a store and its log. A log whose frames are
// of another size than the store's first page is refused, not read.
func TestSwarmWindowAgyLogPageSizeDiffers(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	writeSwarmWindowFixture(t, path, string(agyConversation(4096, 3000).build(t)))
	small := agyConversation(1024, 3000)
	small.requests[2].input = 77
	frames := agySave(small.build(t), 1024, true)
	writeSwarmWindowFixture(t, path+"-wal", string(agyLog(1024, frames[1:])))
	if got, reason := readAgyStore(t, bindings, proc); reason != string(swarmAgyNotSQLite) {
		t.Fatalf("window = %+v, reason = %q, want the store refused", got, reason)
	}
}

// SQLite on a big-endian machine sets the low bit of the log's magic number and
// sums the header in that byte order. The reader checks the header sum, so the
// order counts: the save in such a log is read, and the same log with the bit
// cleared fails its header check and is ignored.
func TestSwarmWindowAgyBigEndianLogChecksum(t *testing.T) {
	const pageSize = 4096
	base := agyConversation(pageSize, 3000)
	saved := agyConversation(pageSize, 3000)
	saved.requests = append(saved.requests[:3:3], agyRequest{input: 200, cacheRead: 24800, window: 512000, steps: []uint64{6}})
	log := agyOrderedLog(pageSize, agySave(saved.build(t), pageSize, true), true)
	cleared := bytes.Clone(log)
	cleared[3] &^= 1
	for _, test := range []struct {
		name string
		log  []byte
		want int64
	}{{"big-endian sums", log, 25_000}, {"big-endian sums under a little-endian magic", cleared, 462_000}} {
		t.Run(test.name, func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			writeSwarmWindowFixture(t, path, string(base.build(t)))
			writeSwarmWindowFixture(t, path+"-wal", string(test.log))
			if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != test.want {
				t.Fatalf("window = %+v, reason = %q, want %d tokens", got, reason, test.want)
			}
		})
	}
}

// A binding's agy_home must be absolute. A relative one would name a store
// below whatever directory the view server runs in.
func TestSwarmWindowAgyRelativeHome(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": "antigravity-cli", "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-agy", agyFixtureNative, root)
	path := filepath.Join(root, "antigravity-cli", "conversations", agyFixtureNative+".db")
	writeSwarmWindowFixture(t, path, string(agyConversation(4096, 3000).build(t)))
	t.Chdir(root)
	if got, reason := readAgyStore(t, bindings, proc); reason != "Session transcript could not be resolved" {
		t.Fatalf("store below a relative home was read: %+v, reason %q", got, reason)
	}
}

// A checkpoint step without a time still counts as a compaction, and the page
// shows no time for it rather than the zero time.
func TestSwarmWindowAgyCheckpointWithoutTime(t *testing.T) {
	bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
	store := agyConversation(4096, 3000)
	store.steps[3].created = time.Time{}
	writeSwarmWindowFixture(t, path, string(store.build(t)))
	if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 || got.Compactions != 1 || got.LastCompactionAt != nil {
		t.Fatalf("window = %+v, reason = %q, want one compaction without a time", got, reason)
	}
}

// An index entry goes to overflow pages at a lower size than a table row. An
// entry between the two limits must be read by the index rule.
func TestSwarmWindowAgyLongIndexEntries(t *testing.T) {
	for _, pageSize := range []int{512, 1024, 4096} {
		usable := pageSize
		indexLimit, tableLimit := (usable-12)*64/255-23, usable-35
		pad := (indexLimit+tableLimit)/2 - 8
		t.Run(fmt.Sprint(pageSize), func(t *testing.T) {
			bindings, proc, path := fixtureAgyWindowStore(t, agyFixtureNative)
			store := agyConversation(pageSize, 3000)
			store.indexPad = pad
			writeSwarmWindowFixture(t, path, string(store.build(t)))
			if got, reason := readAgyStore(t, bindings, proc); reason != "" || got.UsedTokens != 462_000 || got.Compactions != 1 ||
				got.LastCompactionAt == nil || !got.LastCompactionAt.Equal(agyTime(3)) {
				t.Fatalf("window = %+v, reason = %q, want one compaction at %v", got, reason, agyTime(3))
			}
		})
	}
}
