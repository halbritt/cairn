package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

// Antigravity ("agy") keeps one SQLite file per conversation, in write-ahead
// mode: <agy home>/conversations/<conversation ID>.db. Cairn registers the
// conversation ID as the native session ID. The gen_metadata table has one row
// per model request, a serialized exa.cortex_pb.CortexStepGeneratorMetadata.
// The field numbers below carry the names from the protobuf descriptors that
// the agy client embeds (checked against agy 1.5.20).
//
// The Go module has no SQLite driver, and SQLite's own client creates -wal and
// -shm files and takes locks beside a store it only reads. This reader takes
// no lock and writes nothing. It fetches the b-tree pages on the way to the
// rows it needs: the schema page, the right edge of the generation table, one
// or two step rows and the step-type index. Such a page holds the first part
// of each row on it, text included, and the reader decodes only the fields
// named below from it. Past that first part, on overflow pages, where most of
// a prompt lies, it fetches only chain pointers, field tags, field lengths and
// the named fields.
const (
	swarmHarnessAgy = "agy"

	// CortexStepGeneratorMetadata
	swarmAgyChatModel   = 1 // chat_model, a ChatModelMetadata
	swarmAgyStepIndices = 2 // step_indices
	// ChatModelMetadata
	swarmAgyUsage         = 4  // usage, a ModelUsageStats
	swarmAgyChatStart     = 9  // chat_start_metadata, a ChatStartMetadata
	swarmAgyResponseModel = 19 // response_model
	// ModelUsageStats
	swarmAgyInputTokens      = 2 // input_tokens, without cached tokens
	swarmAgyCacheWriteTokens = 4 // cache_write_tokens
	swarmAgyCacheReadTokens  = 5 // cache_read_tokens
	// ChatStartMetadata and its ContextWindowMetadata
	swarmAgyContextWindow    = 10 // context_window_metadata
	swarmAgyMaxContextTokens = 4  // max_context_tokens
	// CortexStepMetadata, and the seconds and nanos of its Timestamp
	swarmAgyCreatedAt = 1 // created_at
	// CORTEX_STEP_TYPE_CHECKPOINT: Antigravity's compaction
	swarmAgyCheckpointStep = 23

	// One reading fetches at most this many bytes from a store and its log.
	// Each fetch counts for at least swarmAgyReadCost bytes, so a reading is
	// also at most 65,536 fetches.
	swarmAgyReadLimit = 4 << 20
	swarmAgyReadCost  = 64
	// A write-ahead log with more frames in use is not indexed.
	swarmAgyMaxFrames = 4096
	swarmAgyMaxDepth  = 16
	// A failed request leaves a generation row without usage. Look this far
	// back for the newest request that the model counted.
	swarmAgyMaxFailed = 128
	// A reading that a save or a checkpoint overlapped is taken again.
	swarmAgyAttempts  = 3
	swarmAgyLogHeader = 32
	swarmAgyLogFrame  = 24

	swarmAgyGenerationTable = "CREATE TABLE `gen_metadata` (`idx` integer,`data` blob,"
	swarmAgyStepTable       = "CREATE TABLE `steps` (`idx` integer,`step_type` integer NOT NULL DEFAULT 0,`status` integer NOT NULL DEFAULT 0,`has_subtrajectory` numeric NOT NULL DEFAULT false,`metadata` blob,"
	swarmAgyRowidKey        = "PRIMARY KEY (`idx`)"
	swarmAgyStepTypeIndex   = "CREATE INDEX `idx_steps_step_type` ON `steps`(`step_type`)"
)

// swarmAgyRefusal is a store this reader does not decode. Its text is the
// reason shown for the session.
type swarmAgyRefusal string

func (refusal swarmAgyRefusal) Error() string { return string(refusal) }

const (
	swarmAgyNotSQLite  swarmAgyRefusal = "Antigravity conversation store is not a supported SQLite file"
	swarmAgyBadSchema  swarmAgyRefusal = "Antigravity conversation store has an unsupported schema"
	swarmAgyBadPage    swarmAgyRefusal = "Antigravity conversation store has a page this reader cannot decode"
	swarmAgyBadRecord  swarmAgyRefusal = "Antigravity generation record has an unsupported encoding"
	swarmAgyNoRequest  swarmAgyRefusal = "Antigravity conversation store has no model request with token usage and a step time"
	swarmAgyTooLarge   swarmAgyRefusal = "Antigravity conversation store needs more than the 4 MiB read limit"
	swarmAgyLongLog    swarmAgyRefusal = "Antigravity write-ahead log has more frames than this reader indexes"
	swarmAgyUnfinished swarmAgyRefusal = "Antigravity conversation store has an unfinished rollback journal"
)

var swarmAgyConversationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// swarmAgyStorePath maps a Cairn session to its conversation store. The home
// is the binding's agy_home, or the client's default under the user's home,
// the same rule the lifecycle watcher uses.
func swarmAgyStorePath(session swarmLocalSession) (home, path string, err error) {
	home = session.AgyHome
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		home = filepath.Join(user, ".gemini", "antigravity-cli")
	}
	if !filepath.IsAbs(home) || !swarmAgyConversationID.MatchString(session.NativeSessionID) {
		return "", "", errors.New("session does not name an Antigravity conversation")
	}
	return home, filepath.Join(home, "conversations", session.NativeSessionID+".db"), nil
}

// measureAgy reads a store without a lock. A reading counts only when the
// store and its write-ahead log have the same size and times before and after
// it. SQLite changes the store file only at a checkpoint and the log only at a
// save, so an unchanged pair was a committed state for the whole read.
func (file swarmWindowFile) measureAgy(ctx context.Context, access swarmTranscriptAccess, root *os.Root, store *os.File,
	cache, next map[swarmTranscriptStamp]cachedSwarmWindow) cachedSwarmWindow {
	return swarmAgyRead(ctx, file, access, root, store, cache, next,
		func(reading *swarmAgyReading) (cachedSwarmWindow, error) {
			window, err := reading.window()
			return cachedSwarmWindow{window: window}, err
		},
		func(reason string) cachedSwarmWindow { return cachedSwarmWindow{reason: reason} })
}

// swarmAgyRead takes a reading of a store with read, again when the store or
// its log changed under it. refused makes the result for a reason. A result is
// kept in next for the state of the store and the log that it was read from.
func swarmAgyRead[T any](ctx context.Context, file swarmWindowFile, access swarmTranscriptAccess, root *os.Root, store *os.File,
	cache, next map[swarmTranscriptStamp]T, read func(*swarmAgyReading) (T, error), refused func(string) T) T {
	for attempt := 0; attempt < swarmAgyAttempts; attempt++ {
		if result, done := swarmAgyAttempt(ctx, file, access, root, store, cache, next, read, refused); done {
			return result
		}
	}
	return refused("Antigravity conversation store changed while it was read")
}

// swarmAgyAttempt takes one reading. It reports false when the store or its
// log changed under the reading.
func swarmAgyAttempt[T any](ctx context.Context, file swarmWindowFile, access swarmTranscriptAccess, root *os.Root, store *os.File,
	cache, next map[swarmTranscriptStamp]T, read func(*swarmAgyReading) (T, error), refused func(string) T) (T, bool) {
	var none T
	fail := func(reason string) (T, bool) { return refused(reason), true }
	// Each attempt opens the log that is there now. The client removes the log
	// when it closes the store and starts another at its next save, and an
	// earlier log must not lie over a store that has moved on.
	log, err := access.open(root, file.relative+"-wal")
	switch {
	case err == nil:
		defer log.Close()
	case errors.Is(err, errSwarmTranscriptLink):
		// The open found another file under the log's name than the one it
		// had opened. When the name is a regular file now, or is gone, the
		// client replaced its log during the open: this reading is taken
		// again. A name that is still no regular file is a link and stays
		// refused.
		if named, statErr := root.Lstat(file.relative + "-wal"); errors.Is(statErr, os.ErrNotExist) || statErr == nil && named.Mode().IsRegular() {
			return none, false
		}
		return fail("Antigravity write-ahead log could not be opened read-only")
	case !errors.Is(err, os.ErrNotExist):
		return fail("Antigravity write-ahead log could not be opened read-only")
	}
	current, reason := file.stampAgy(access, store, log)
	if reason != "" {
		return fail(reason)
	}
	input := func(f *os.File) io.ReaderAt {
		if access.reader != nil {
			return access.reader(f)
		}
		return f
	}
	// An OpenCode log is read through its index, which lies beside it while
	// the log is in use. The index is part of the state that a cached
	// reading was taken from: a writer's commit changes its header.
	var shm *os.File
	var shmIdentity swarmTranscriptIdentity
	if file.harness == wake.HarnessOpenCode {
		if log != nil {
			if info, err := access.stat(log); err != nil || info.Size() > 0 && info.Size() <= swarmAgyLogHeader {
				return fail("OpenCode write-ahead log is shorter than its header")
			}
		}
		if current.log.size > 0 {
			var retry bool
			if shm, shmIdentity, reason, retry = file.openShm(access, root); retry {
				return none, false
			} else if reason != "" {
				return fail(reason)
			}
			defer shm.Close()
			if current.index, reason = file.indexStamp(access, shm, input(shm)); reason != "" {
				return fail(reason)
			}
		}
	}
	if cached, ok := next[current]; ok {
		return cached, true
	}
	if cached, ok := cache[current]; ok {
		next[current] = cached
		return cached, true
	}
	journal, err := root.Lstat(file.relative + "-journal")
	reading := swarmAgyReading{ctx: ctx, store: input(store), storeSize: current.size, journal: err == nil && journal.Size() > 0}
	if current.log.size > 0 {
		reading.log, reading.logSize = input(log), current.log.size
	}
	if shm != nil {
		reading.shm = input(shm)
	}
	measured, err := read(&reading)
	var refusal swarmAgyRefusal
	settled := err == nil
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return fail("Context read canceled")
	case errors.Is(err, swarmWalIndexChanged):
		return none, false
	case errors.As(err, &refusal):
		// A journal can go away while the store keeps its size and times.
		measured, settled = refused(string(refusal)), refusal != swarmAgyUnfinished
	default:
		measured = refused("Antigravity conversation store could not be read")
	}
	after, reason := file.stampAgy(access, store, log)
	if reason != "" {
		return fail(reason)
	}
	if shm != nil {
		if after.index, reason = file.indexStamp(access, shm, input(shm)); reason != "" {
			return fail(reason)
		}
	}
	// The log beside the name belongs to the file that the name has now. A
	// tool that put another file there ends this reading too.
	named, err := root.Lstat(file.relative)
	opened, statErr := store.Stat()
	if after != current || err != nil || statErr != nil || !os.SameFile(named, opened) {
		return none, false
	}
	if shm != nil && !file.sameShm(access, root, shm, shmIdentity) {
		return none, false
	}
	// The log beside the store is still the one that was read, and a log
	// that was not there has not appeared.
	if file.harness == wake.HarnessOpenCode && !file.sameLog(access, root, log) {
		return none, false
	}
	if settled {
		next[current] = measured
	}
	return measured, true
}

// stampAgy identifies the state of a store and of the write-ahead log beside
// it. A log without a frame, which SQLite leaves while a reader has the store
// open, counts as no log.
func (file swarmWindowFile) stampAgy(access swarmTranscriptAccess, store, log *os.File) (swarmTranscriptStamp, string) {
	info, err := access.stat(store)
	if err != nil || !info.Mode().IsRegular() {
		return swarmTranscriptStamp{}, "Session transcript is not a regular file"
	}
	current, owned := file.stamped(info)
	if !owned {
		return swarmTranscriptStamp{}, "Session transcript is not owned by this user"
	}
	if log == nil {
		return current, ""
	}
	info, err = access.stat(log)
	if err != nil {
		return swarmTranscriptStamp{}, "Antigravity write-ahead log could not be inspected"
	}
	held, owned := file.stamped(info)
	if !owned {
		return swarmTranscriptStamp{}, "Antigravity write-ahead log is not a regular file of this user"
	}
	if held.size > swarmAgyLogHeader {
		current.log = swarmTranscriptLog{identity: held.identity, size: held.size, modified: held.modified, changed: held.changed}
	}
	return current, ""
}

// swarmAgyReading is one pass over a store: the committed pages of the
// database file, overlaid by the newer committed pages in its write-ahead log.
type swarmAgyReading struct {
	ctx        context.Context
	store, log io.ReaderAt
	storeSize  int64
	logSize    int64
	journal    bool // a rollback journal with content lies beside the store
	// shm, when set, is the index of the log (swarm_window_wal.go). The
	// reading then takes its frames from the index, which it checks.
	shm     io.ReaderAt
	salts   uint64          // the salts of the log header
	checked map[uint32]bool // pages whose frame header was checked

	pageSize int
	usable   int
	pages    uint32
	frames   map[uint32]int64  // page number: offset of its newest committed image in the log
	budget   int64             // bytes this reading may still fetch
	held     map[uint32][]byte // b-tree pages already read
	payloads bool              // the step table has its payload columns in the order of swarmAgyStepPayloadColumns
}

func (r *swarmAgyReading) window() (swarmWindow, error) {
	r.budget, r.held = swarmAgyReadLimit, make(map[uint32][]byte)
	if err := r.open(); err != nil {
		return swarmWindow{}, err
	}
	generations, steps, stepTypes, err := r.schema()
	if err != nil {
		return swarmWindow{}, err
	}
	window := swarmWindow{Source: "agy conversation store"}
	key, record, err := r.last(generations)
	for back := 0; err == nil && record != nil && window.MeasuredAt.IsZero(); back++ {
		var generation swarmAgyGeneration
		if generation, err = r.generation(record); err != nil {
			break
		}
		if generation.used > 0 && generation.stepped {
			window.UsedTokens, window.WindowTokens, window.Model = generation.used, generation.window, generation.model
			if window.MeasuredAt, err = r.stepTime(steps, generation.step); err != nil || !window.MeasuredAt.IsZero() {
				break
			}
		}
		if key == 0 || back == swarmAgyMaxFailed {
			break
		}
		key--
		record, err = r.row(generations, key)
	}
	if err != nil {
		return swarmWindow{}, err
	}
	if window.MeasuredAt.IsZero() {
		return swarmWindow{}, swarmAgyNoRequest
	}
	// An index holds an entry once and in the order of its row keys. Entries
	// that repeat or go back are cell pointers that share a cell.
	// A row key can be negative, so the first entry is compared with nothing.
	newest, ordered := int64(math.MinInt64), true
	if err := r.indexed(stepTypes, 0, make(map[uint32]bool), swarmAgyCheckpointStep, func(step int64) {
		ordered = ordered && (window.Compactions == 0 || step > newest)
		window.Compactions++
		newest = max(newest, step)
	}); err != nil {
		return swarmWindow{}, err
	}
	if !ordered {
		return swarmWindow{}, swarmAgyBadPage
	}
	if window.Compactions > 0 {
		at, err := r.stepTime(steps, newest)
		if err != nil {
			return swarmWindow{}, err
		}
		if !at.IsZero() {
			window.LastCompactionAt = &at
		}
	}
	if window.WindowTokens > 0 {
		window.WindowSource = swarmWindowSourceSession
	}
	window.NearLimit = window.WindowTokens > 0 && window.UsedTokens >= window.WindowTokens-window.WindowTokens/10
	return window, nil
}

func (r *swarmAgyReading) open() error {
	logPages, err := r.indexLog()
	if err != nil {
		return err
	}
	header := make([]byte, 100)
	if err := r.spend(len(header)); err != nil {
		return err
	}
	if at, ok := r.frames[1]; ok {
		if err = r.checkFrame(1, at); err == nil {
			err = swarmAgyReadFull(r.log, header, at)
		}
	} else if r.storeSize < int64(len(header)) {
		return swarmAgyNotSQLite
	} else {
		err = swarmAgyReadFull(r.store, header, 0)
	}
	if err != nil {
		return err
	}
	size := int(binary.BigEndian.Uint16(header[16:]))
	if size == 1 {
		size = 65536
	}
	usable := size - int(header[20])
	if string(header[:16]) != "SQLite format 3\x00" || size < 512 || size&(size-1) != 0 || usable < 480 ||
		r.frames != nil && size != r.pageSize ||
		header[18] < 1 || header[18] > 2 || header[19] < 1 || header[19] > 2 ||
		header[21] != 64 || header[22] != 32 || header[23] != 32 || binary.BigEndian.Uint32(header[56:]) != 1 {
		return swarmAgyNotSQLite
	}
	if header[18] == 1 && r.journal {
		return swarmAgyUnfinished
	}
	r.pageSize, r.usable, r.pages = size, usable, logPages
	if r.frames == nil {
		r.pages = uint32(min(r.storeSize/int64(size), math.MaxUint32))
	}
	return nil
}

// indexLog finds the newest committed image of each page in the write-ahead
// log, and returns the database size that the last commit recorded. A frame
// counts when it carries the salts of the log header and a commit frame
// follows it or it is one. The checksum that SQLite also chains over every
// frame is not recomputed, because that reads the whole log: a frame torn by a
// crash gives a page that fails the checks on pages and records, or an older
// page of the same store.
func (r *swarmAgyReading) indexLog() (uint32, error) {
	if r.log == nil || r.logSize <= swarmAgyLogHeader {
		return 0, nil
	}
	header := make([]byte, swarmAgyLogHeader)
	if err := r.spend(len(header)); err != nil {
		return 0, err
	}
	if err := swarmAgyReadFull(r.log, header, 0); err != nil {
		return 0, err
	}
	magic := binary.BigEndian.Uint32(header)
	size := int(binary.BigEndian.Uint32(header[8:]))
	first, second := swarmAgyLogChecksum(header[:24], magic&1 == 1)
	// SQLite ignores a log whose header fails these checks.
	valid := magic&^1 == 0x377f0682 && binary.BigEndian.Uint32(header[4:]) == 3007000 && size >= 512 && size <= 65536 && size&(size-1) == 0 &&
		first == binary.BigEndian.Uint32(header[24:]) && second == binary.BigEndian.Uint32(header[28:])
	if r.shm != nil {
		return r.indexShm(header, valid)
	}
	if !valid {
		return 0, nil
	}
	stride := int64(swarmAgyLogFrame + size)
	count := (r.logSize - swarmAgyLogHeader) / stride
	salts := binary.BigEndian.Uint64(header[16:])
	committed, pending := make(map[uint32]int64), make(map[uint32]int64)
	var pages uint32
	frame := make([]byte, swarmAgyLogFrame)
	for index := int64(0); index < count; index++ {
		at := swarmAgyLogHeader + index*stride
		if err := r.spend(len(frame)); err != nil {
			return 0, err
		}
		if err := swarmAgyReadFull(r.log, frame, at); err != nil {
			return 0, err
		}
		page := binary.BigEndian.Uint32(frame)
		if binary.BigEndian.Uint64(frame[8:]) != salts || page == 0 {
			break
		}
		// SQLite starts a log again at the top of its file and keeps the
		// file's length. Only frames of the log in use count for the limit.
		if index == swarmAgyMaxFrames {
			return 0, swarmAgyLongLog
		}
		pending[page] = at + swarmAgyLogFrame
		if size := binary.BigEndian.Uint32(frame[4:]); size != 0 {
			for page, at := range pending {
				committed[page] = at
			}
			clear(pending)
			pages = size
		}
	}
	if len(committed) > 0 {
		r.frames, r.pageSize = committed, size
	}
	return pages, nil
}

func swarmAgyLogChecksum(data []byte, bigEndian bool) (first, second uint32) {
	var order binary.ByteOrder = binary.LittleEndian
	if bigEndian {
		order = binary.BigEndian
	}
	for ; len(data) >= 8; data = data[8:] {
		first += order.Uint32(data) + second
		second += order.Uint32(data[4:]) + first
	}
	return first, second
}

func swarmAgyReadFull(file io.ReaderAt, buf []byte, offset int64) error {
	n, err := file.ReadAt(buf, offset)
	if n == len(buf) {
		return nil
	}
	if err == nil || err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (r *swarmAgyReading) spend(count int) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.budget -= int64(max(count, swarmAgyReadCost)); r.budget < 0 {
		return swarmAgyTooLarge
	}
	return nil
}

// read copies part of the newest committed image of one page.
func (r *swarmAgyReading) read(page uint32, offset int, buf []byte) error {
	if page == 0 || page > r.pages || offset < 0 || offset+len(buf) > r.pageSize {
		return swarmAgyBadPage
	}
	if err := r.spend(len(buf)); err != nil {
		return err
	}
	if at, ok := r.frames[page]; ok {
		if err := r.checkFrame(page, at); err != nil {
			return err
		}
		return swarmAgyReadFull(r.log, buf, at+int64(offset))
	}
	return swarmAgyReadFull(r.store, buf, int64(page-1)*int64(r.pageSize)+int64(offset))
}

const (
	swarmAgyIndexInterior = 0x02
	swarmAgyTableInterior = 0x05
	swarmAgyIndexLeaf     = 0x0a
	swarmAgyTableLeaf     = 0x0d
)

type swarmAgyNode struct {
	data     []byte // the usable part of the page
	kind     byte
	cells    int
	pointers int    // offset of the cell pointer array
	right    uint32 // rightmost child of an interior page
}

func (r *swarmAgyReading) node(page uint32) (swarmAgyNode, error) {
	data, ok := r.held[page]
	if ok {
		// A held page needs no fetch. It is charged like one, so that work on
		// held pages also ends with the budget or with the context.
		if err := r.spend(0); err != nil {
			return swarmAgyNode{}, err
		}
	} else {
		data = make([]byte, r.pageSize)
		if err := r.read(page, 0, data); err != nil {
			return swarmAgyNode{}, err
		}
		r.held[page] = data
	}
	base := 0
	if page == 1 {
		base = 100
	}
	node := swarmAgyNode{data: data[:r.usable], kind: data[base], cells: int(binary.BigEndian.Uint16(data[base+3:])), pointers: base + 8}
	switch node.kind {
	case swarmAgyTableInterior, swarmAgyIndexInterior:
		node.pointers, node.right = base+12, binary.BigEndian.Uint32(data[base+8:])
	case swarmAgyTableLeaf, swarmAgyIndexLeaf:
	default:
		return swarmAgyNode{}, swarmAgyBadPage
	}
	// SQLite takes an interior page without a cell as damage, except page 1.
	if node.pointers+2*node.cells > len(node.data) || node.cells == 0 && node.right != 0 && page != 1 {
		return swarmAgyNode{}, swarmAgyBadPage
	}
	return node, nil
}

func (node swarmAgyNode) cell(index int) ([]byte, error) {
	at := int(binary.BigEndian.Uint16(node.data[node.pointers+2*index:]))
	if at < node.pointers+2*node.cells || at >= len(node.data) {
		return nil, swarmAgyBadPage
	}
	return node.data[at:], nil
}

// swarmAgyVarint decodes SQLite's big-endian variable-length integer. It
// returns a size of 0 for a truncated one.
func swarmAgyVarint(data []byte) (uint64, int) {
	var value uint64
	for index := 0; index < 8; index++ {
		if index >= len(data) {
			return 0, 0
		}
		value = value<<7 | uint64(data[index]&0x7f)
		if data[index] < 0x80 {
			return value, index + 1
		}
	}
	if len(data) < 9 {
		return 0, 0
	}
	return value<<8 | uint64(data[8]), 9
}

// swarmAgyRecord is the record of one cell: its first bytes on the b-tree page
// and the rest on a chain of overflow pages, which is followed only as far as
// a read needs.
type swarmAgyRecord struct {
	reading *swarmAgyReading
	size    int64
	local   []byte
	chain   []uint32
	linked  map[uint32]bool // the pages of chain
	next    uint32
}

func (r *swarmAgyReading) record(cell []byte, size uint64, index bool) (*swarmAgyRecord, error) {
	usable := int64(r.usable)
	limit := usable - 35
	if index {
		limit = (usable-12)*64/255 - 23
	}
	if size > math.MaxInt32 {
		return nil, swarmAgyBadPage
	}
	local := int64(size)
	if local > limit {
		least := (usable-12)*32/255 - 23
		if local = least + (int64(size)-least)%(usable-4); local > limit {
			local = least
		}
	}
	record := &swarmAgyRecord{reading: r, size: int64(size)}
	if local < record.size {
		if int64(len(cell)) < local+4 {
			return nil, swarmAgyBadPage
		}
		record.next = binary.BigEndian.Uint32(cell[local:])
	} else if int64(len(cell)) < local {
		return nil, swarmAgyBadPage
	}
	record.local = cell[:local]
	return record, nil
}

func (record *swarmAgyRecord) readAt(buf []byte, offset int64) error {
	if offset < 0 || int64(len(buf)) > record.size-offset {
		return swarmAgyBadPage
	}
	span := int64(record.reading.usable - 4)
	for len(buf) > 0 {
		if offset < int64(len(record.local)) {
			n := copy(buf, record.local[offset:])
			buf, offset = buf[n:], offset+int64(n)
			continue
		}
		rest := offset - int64(len(record.local))
		link := int(rest / span)
		for len(record.chain) <= link {
			// A chain that ends early or comes to one of its pages again is damaged.
			if record.next == 0 || record.linked[record.next] {
				return swarmAgyBadPage
			}
			if record.linked == nil {
				record.linked = make(map[uint32]bool)
			}
			record.linked[record.next] = true
			var next [4]byte
			if err := record.reading.read(record.next, 0, next[:]); err != nil {
				return err
			}
			record.chain = append(record.chain, record.next)
			record.next = binary.BigEndian.Uint32(next[:])
		}
		within := rest % span
		n := int(min(int64(len(buf)), span-within))
		if err := record.reading.read(record.chain[link], int(4+within), buf[:n]); err != nil {
			return err
		}
		buf, offset = buf[n:], offset+int64(n)
	}
	return nil
}

type swarmAgyColumn struct {
	kind         uint64 // SQLite serial type
	offset, size int64
}

func (column swarmAgyColumn) blob() bool { return column.kind >= 12 && column.kind%2 == 0 }

// columns locates the first count columns of a record.
func (record *swarmAgyRecord) columns(count int) ([]swarmAgyColumn, error) {
	return record.locate(count, false)
}

// locate locates the first count columns of a record. With short, a record
// that holds fewer columns gives the ones it holds: SQLite leaves a row that
// was written before ALTER TABLE added a column as it was, and that column
// reads as NULL.
func (record *swarmAgyRecord) locate(count int, short bool) ([]swarmAgyColumn, error) {
	// A record begins with the length of its header, and the values of its
	// columns follow the header. Only the header is read: with a small page
	// the values of the first columns can lie on an overflow page.
	header := make([]byte, min(record.size, 9))
	if err := record.readAt(header, 0); err != nil {
		return nil, err
	}
	length, at := swarmAgyVarint(header)
	if at == 0 || length > uint64(record.size) {
		return nil, swarmAgyBadPage
	}
	header = make([]byte, min(length, uint64(9+9*count)))
	if err := record.readAt(header, 0); err != nil {
		return nil, err
	}
	end := int(min(length, uint64(len(header))))
	columns := make([]swarmAgyColumn, 0, count)
	for offset := int64(length); len(columns) < count; {
		if at >= end {
			if short && end == int(length) {
				break
			}
			return nil, swarmAgyBadPage
		}
		kind, used := swarmAgyVarint(header[at:end])
		var size int64
		switch {
		case used == 0, kind == 10, kind == 11, kind > math.MaxInt32:
			return nil, swarmAgyBadPage
		case kind >= 12:
			size = int64(kind-12) / 2
		case kind == 5:
			size = 6
		case kind == 6, kind == 7:
			size = 8
		case kind <= 4:
			size = int64(kind)
		}
		if size > record.size-offset {
			return nil, swarmAgyBadPage
		}
		columns = append(columns, swarmAgyColumn{kind: kind, offset: offset, size: size})
		at, offset = at+used, offset+size
	}
	return columns, nil
}

func (record *swarmAgyRecord) integer(column swarmAgyColumn) (int64, bool, error) {
	switch column.kind {
	case 8, 9:
		return int64(column.kind - 8), true, nil
	case 1, 2, 3, 4, 5, 6:
		var raw [8]byte
		if err := record.readAt(raw[8-column.size:], column.offset); err != nil {
			return 0, false, err
		}
		unused := uint(64 - 8*column.size)
		return int64(binary.BigEndian.Uint64(raw[:])<<unused) >> unused, true, nil
	}
	return 0, false, nil
}

func (record *swarmAgyRecord) text(column swarmAgyColumn, limit int64) (string, bool, error) {
	if column.kind < 13 || column.kind%2 == 0 || column.size > limit {
		return "", false, nil
	}
	text := make([]byte, column.size)
	if err := record.readAt(text, column.offset); err != nil {
		return "", false, err
	}
	return string(text), true, nil
}

// schema returns the root pages of the generation table, of the step table and
// of the index on the step type. It refuses a store whose column order or row
// key differs from the one the field positions in this file assume.
func (r *swarmAgyReading) schema() (generations, steps, stepTypes uint32, err error) {
	err = r.rows(1, 0, make(map[uint32]bool), func(record *swarmAgyRecord) error {
		columns, err := record.columns(5)
		if err != nil {
			return err
		}
		name, ok, err := record.text(columns[1], 64)
		if err != nil || !ok || name != "gen_metadata" && name != "steps" && name != "idx_steps_step_type" {
			return err
		}
		root, rooted, err := record.integer(columns[3])
		if err != nil {
			return err
		}
		sql, ok, err := record.text(columns[4], 1024)
		if err != nil {
			return err
		}
		if !ok || !rooted || root < 2 || root > math.MaxUint32 {
			return swarmAgyBadSchema
		}
		keyed := func(prefix string) bool {
			return strings.HasPrefix(sql, prefix) && strings.Contains(sql[len(prefix):], swarmAgyRowidKey)
		}
		switch {
		case name == "gen_metadata" && keyed(swarmAgyGenerationTable):
			generations = uint32(root)
		case name == "steps" && keyed(swarmAgyStepTable):
			steps = uint32(root)
			r.payloads = strings.HasPrefix(sql[len(swarmAgyStepTable):], swarmAgyStepPayloadColumns)
		case name == "idx_steps_step_type" && sql == swarmAgyStepTypeIndex:
			stepTypes = uint32(root)
		default:
			return swarmAgyBadSchema
		}
		return nil
	})
	if err == nil && (generations == 0 || steps == 0 || stepTypes == 0) {
		err = swarmAgyBadSchema
	}
	return generations, steps, stepTypes, err
}

func (r *swarmAgyReading) tableCell(node swarmAgyNode, index int) (int64, *swarmAgyRecord, error) {
	cell, err := node.cell(index)
	if err != nil {
		return 0, nil, err
	}
	size, sized := swarmAgyVarint(cell)
	key, keyed := swarmAgyVarint(cell[sized:])
	if sized == 0 || keyed == 0 {
		return 0, nil, swarmAgyBadPage
	}
	record, err := r.record(cell[sized+keyed:], size, false)
	return int64(key), record, err
}

// rows visits every row of a table in key order. A page of a b-tree has one
// parent, so a walk that comes to a page of seen again is on a damaged tree.
// Without this a few pages that name each other give a walk without end.
func (r *swarmAgyReading) rows(page uint32, depth int, seen map[uint32]bool, visit func(*swarmAgyRecord) error) error {
	if depth > swarmAgyMaxDepth || seen[page] {
		return swarmAgyBadPage
	}
	seen[page] = true
	node, err := r.node(page)
	if err != nil {
		return err
	}
	if node.kind != swarmAgyTableLeaf && node.kind != swarmAgyTableInterior {
		return swarmAgyBadPage
	}
	for index := 0; index < node.cells; index++ {
		if node.kind == swarmAgyTableLeaf {
			_, record, err := r.tableCell(node, index)
			if err == nil {
				err = visit(record)
			}
			if err != nil {
				return err
			}
			continue
		}
		cell, err := node.cell(index)
		if err != nil {
			return err
		}
		if len(cell) < 4 {
			return swarmAgyBadPage
		}
		if err := r.rows(binary.BigEndian.Uint32(cell), depth+1, seen, visit); err != nil {
			return err
		}
	}
	if node.kind == swarmAgyTableInterior {
		return r.rows(node.right, depth+1, seen, visit)
	}
	return nil
}

// last returns the row with the largest key, or no record for an empty table.
func (r *swarmAgyReading) last(root uint32) (int64, *swarmAgyRecord, error) {
	page := root
	for depth := 0; depth <= swarmAgyMaxDepth; depth++ {
		node, err := r.node(page)
		if err != nil {
			return 0, nil, err
		}
		switch {
		case node.kind == swarmAgyTableInterior:
			page = node.right
		case node.kind != swarmAgyTableLeaf:
			return 0, nil, swarmAgyBadPage
		case node.cells == 0:
			return 0, nil, nil
		default:
			return r.tableCell(node, node.cells-1)
		}
	}
	return 0, nil, swarmAgyBadPage
}

// row returns the row with this key, or no record.
func (r *swarmAgyReading) row(root uint32, key int64) (*swarmAgyRecord, error) {
	page := root
	for depth := 0; depth <= swarmAgyMaxDepth; depth++ {
		node, err := r.node(page)
		if err != nil {
			return nil, err
		}
		if node.kind != swarmAgyTableLeaf && node.kind != swarmAgyTableInterior {
			return nil, swarmAgyBadPage
		}
		page = node.right
		for index := 0; index < node.cells; index++ {
			cell, err := node.cell(index)
			if err != nil {
				return nil, err
			}
			if node.kind == swarmAgyTableLeaf {
				_, sized := swarmAgyVarint(cell)
				found, keyed := swarmAgyVarint(cell[sized:])
				if sized == 0 || keyed == 0 {
					return nil, swarmAgyBadPage
				}
				if int64(found) == key {
					_, record, err := r.tableCell(node, index)
					return record, err
				}
				continue
			}
			if len(cell) < 4 {
				return nil, swarmAgyBadPage
			}
			// An interior cell holds the largest key of its left child.
			largest, keyed := swarmAgyVarint(cell[4:])
			if keyed == 0 {
				return nil, swarmAgyBadPage
			}
			if key <= int64(largest) {
				page = binary.BigEndian.Uint32(cell)
				break
			}
		}
		if node.kind == swarmAgyTableLeaf {
			return nil, nil
		}
	}
	return nil, swarmAgyBadPage
}

// indexed visits the row key of every entry whose first column equals want, in
// an index on one integer column. It descends only where such an entry can be,
// and like rows it enters a page once.
func (r *swarmAgyReading) indexed(page uint32, depth int, seen map[uint32]bool, want int64, visit func(int64)) error {
	if depth > swarmAgyMaxDepth || seen[page] {
		return swarmAgyBadPage
	}
	seen[page] = true
	node, err := r.node(page)
	if err != nil {
		return err
	}
	if node.kind != swarmAgyIndexLeaf && node.kind != swarmAgyIndexInterior {
		return swarmAgyBadPage
	}
	for index := 0; index < node.cells; index++ {
		cell, err := node.cell(index)
		if err != nil {
			return err
		}
		var child uint32
		if node.kind == swarmAgyIndexInterior {
			if len(cell) < 4 {
				return swarmAgyBadPage
			}
			child, cell = binary.BigEndian.Uint32(cell), cell[4:]
		}
		size, sized := swarmAgyVarint(cell)
		if sized == 0 {
			return swarmAgyBadPage
		}
		record, err := r.record(cell[sized:], size, true)
		if err != nil {
			return err
		}
		columns, err := record.columns(2)
		if err != nil {
			return err
		}
		found, ok, err := record.integer(columns[0])
		if err != nil {
			return err
		}
		if !ok {
			return swarmAgyBadSchema
		}
		// The left child of an interior entry holds the entries before it.
		if node.kind == swarmAgyIndexInterior && found >= want {
			if err := r.indexed(child, depth+1, seen, want, visit); err != nil {
				return err
			}
		}
		if found > want {
			return nil
		}
		if found == want {
			key, ok, err := record.integer(columns[1])
			if err != nil {
				return err
			}
			if !ok {
				return swarmAgyBadSchema
			}
			visit(key)
		}
	}
	if node.kind == swarmAgyIndexInterior {
		return r.indexed(node.right, depth+1, seen, want, visit)
	}
	return nil
}

// swarmAgyMessage is the byte range of a record that holds one protobuf
// message.
type swarmAgyMessage struct {
	record     *swarmAgyRecord
	start, end int64
}

type swarmAgyField struct {
	number uint64
	wire   uint64
	value  uint64          // a varint field
	body   swarmAgyMessage // a length-delimited field
}

// varint decodes the protobuf varint at an offset. After the bytes it is given
// it reads one byte at a time, so that no read runs past a field's tag and
// length into its body.
func (message swarmAgyMessage) varint(at int64, have []byte) (uint64, int64, error) {
	var value uint64
	for size := 0; size < 10; size++ {
		var next [1]byte
		switch {
		case size < len(have):
			next[0] = have[size]
		case at+int64(size) >= message.end:
			return 0, 0, swarmAgyBadRecord
		default:
			if err := message.record.readAt(next[:], at+int64(size)); err != nil {
				return 0, 0, err
			}
		}
		if size == 9 && next[0] > 1 {
			break
		}
		value |= uint64(next[0]&0x7f) << (7 * size)
		if next[0] < 0x80 {
			return value, int64(size + 1), nil
		}
	}
	return 0, 0, swarmAgyBadRecord
}

// fields calls visit for each field of a message. It reads tags, lengths and
// varint values. The body of a length-delimited field stays unread unless
// visit reads it.
func (message swarmAgyMessage) fields(visit func(swarmAgyField) error) error {
	for at := message.start; at < message.end; {
		// A field has at least two bytes. Both are tag or number bytes.
		var head [2]byte
		if message.end-at < int64(len(head)) {
			return swarmAgyBadRecord
		}
		if err := message.record.readAt(head[:], at); err != nil {
			return err
		}
		tag, size, err := message.varint(at, head[:])
		if err != nil {
			return err
		}
		field := swarmAgyField{number: tag >> 3, wire: tag & 7}
		if field.number == 0 || field.number > 1<<29-1 {
			return swarmAgyBadRecord
		}
		at += size
		rest := head[min(size, int64(len(head))):]
		switch field.wire {
		case 0:
			field.value, size, err = message.varint(at, rest)
		case 1:
			size = 8
		case 5:
			size = 4
		case 2:
			var length uint64
			if length, size, err = message.varint(at, rest); err == nil {
				at, size = at+size, int64(min(length, math.MaxInt64))
				field.body = swarmAgyMessage{record: message.record, start: at, end: at + size}
			}
		default:
			err = swarmAgyBadRecord
		}
		if err != nil {
			return err
		}
		if size > message.end-at {
			return swarmAgyBadRecord
		}
		at += size
		if err := visit(field); err != nil {
			return err
		}
	}
	return nil
}

// within runs visit over the fields of a field that holds a message.
func (field swarmAgyField) within(visit func(swarmAgyField) error) error {
	if field.wire != 2 {
		return swarmAgyBadRecord
	}
	return field.body.fields(visit)
}

// swarmAgyGeneration is what one model request recorded.
type swarmAgyGeneration struct {
	used    int64 // tokens the model received: input, cache read and cache write
	window  int64 // the session's context limit for this request; 0 when not recorded
	model   string
	step    int64 // the first step the request produced
	stepped bool
}

func (r *swarmAgyReading) generation(record *swarmAgyRecord) (swarmAgyGeneration, error) {
	var generation swarmAgyGeneration
	columns, err := record.columns(2)
	if err != nil {
		return generation, err
	}
	data := columns[1]
	if !data.blob() {
		if data.kind == 0 {
			return generation, nil
		}
		return generation, swarmAgyBadRecord
	}
	err = swarmAgyMessage{record: record, start: data.offset, end: data.offset + data.size}.fields(func(field swarmAgyField) error {
		switch field.number {
		case swarmAgyChatModel:
			return field.within(generation.chatModel)
		case swarmAgyStepIndices:
			// A repeated number arrives packed in one field or as one field each.
			index := field.value
			switch {
			case generation.stepped:
				return nil
			case field.wire == 2 && field.body.start == field.body.end:
				return nil
			case field.wire == 2:
				var err error
				if index, _, err = field.body.varint(field.body.start, nil); err != nil {
					return err
				}
			case field.wire != 0:
				return swarmAgyBadRecord
			}
			if index > math.MaxUint32 {
				return swarmAgyBadRecord
			}
			generation.step, generation.stepped = int64(index), true
		}
		return nil
	})
	return generation, err
}

func (generation *swarmAgyGeneration) chatModel(field swarmAgyField) error {
	switch field.number {
	case swarmAgyUsage:
		var input, write, read uint64
		err := field.within(func(field swarmAgyField) error {
			var counter *uint64
			switch field.number {
			case swarmAgyInputTokens:
				counter = &input
			case swarmAgyCacheWriteTokens:
				counter = &write
			case swarmAgyCacheReadTokens:
				counter = &read
			default:
				return nil
			}
			if field.wire != 0 {
				return swarmAgyBadRecord
			}
			*counter = field.value
			return nil
		})
		if err != nil {
			return err
		}
		if input > math.MaxInt64 || write > math.MaxInt64-input || read > math.MaxInt64-input-write {
			return swarmAgyBadRecord
		}
		generation.used = int64(input + write + read)
	case swarmAgyChatStart:
		return field.within(func(field swarmAgyField) error {
			if field.number != swarmAgyContextWindow {
				return nil
			}
			return field.within(func(field swarmAgyField) error {
				if field.number != swarmAgyMaxContextTokens {
					return nil
				}
				if field.wire != 0 {
					return swarmAgyBadRecord
				}
				// A limit that is not a positive 32-bit count leaves the window unknown.
				if generation.window = 0; field.value >= 1 && field.value <= math.MaxInt32 {
					generation.window = int64(field.value)
				}
				return nil
			})
		})
	case swarmAgyResponseModel:
		if field.wire != 2 {
			return swarmAgyBadRecord
		}
		if size := field.body.end - field.body.start; size > 0 && size <= 96 {
			name := make([]byte, size)
			if err := field.body.record.readAt(name, field.body.start); err != nil {
				return err
			}
			if swarmModelID.Match(name) {
				generation.model = string(name)
			}
		}
	}
	return nil
}

// stepTime returns the creation time of a step, or the zero time when the
// store has no such step or the step has no time.
func (r *swarmAgyReading) stepTime(root uint32, index int64) (time.Time, error) {
	var created time.Time
	record, err := r.row(root, index)
	if err != nil || record == nil {
		return created, err
	}
	columns, err := record.columns(5)
	if err != nil {
		return created, err
	}
	metadata := columns[4]
	if !metadata.blob() {
		return created, nil
	}
	err = swarmAgyMessage{record: record, start: metadata.offset, end: metadata.offset + metadata.size}.fields(func(field swarmAgyField) error {
		if field.number != swarmAgyCreatedAt {
			return nil
		}
		var seconds, nanos uint64
		err := field.within(func(field swarmAgyField) error {
			if field.wire != 0 {
				return swarmAgyBadRecord
			}
			switch field.number {
			case 1:
				seconds = field.value
			case 2:
				nanos = field.value
			}
			return nil
		})
		// Seconds up to the year 9999, as in a protobuf Timestamp.
		if created = (time.Time{}); err == nil && seconds >= 1 && seconds <= 253402300799 && nanos <= 999999999 {
			created = time.Unix(int64(seconds), int64(nanos)).UTC()
		}
		return err
	})
	return created, err
}
