package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// A store whose write-ahead log is longer than the frames that indexLog reads
// one by one is read through SQLite's index of that log, the -shm file beside
// it (wal.c, "WAL-INDEX FORMAT"). The reader maps the file read-only, takes no
// lock and writes nothing, so it never builds or repairs an index. It uses:
//
//   - the index header, which SQLite keeps twice at the start of the file. The
//     two copies must be the same, carry SQLite's checksum over their first 40
//     bytes in the host's byte order, name the page size and salts of the log
//     header, and name a last committed frame (mxFrame) that the log holds;
//   - the page numbers of frames 1 to mxFrame, which follow the header and then
//     begin each 32 KiB block of the file. The newest of those frames that holds
//     a page is that page's image. SQLite's hash tables only speed up the same
//     search, and frames after mxFrame belong to no committed transaction.
//
// Each frame that a reading uses must carry the log's salts and the page that
// the index names. The last committed frame must be a commit frame that names
// the database size of the index header and carries the running checksum that
// the header holds. The checksum that SQLite chains over
// every frame is not recomputed: that reads the whole log, and SQLite's own
// readers do not recompute it either once the index is built.
//
// The index changes while a writer commits or a checkpoint restarts the log.
// The identity of the index and its header are part of the state that a
// reading is kept for (swarmTranscriptStamp.index), and are read again after
// the reading: a reading over an index that changed is taken again, as is one
// over a log or store whose state changed.
const (
	swarmWalIndexHeader = 136   // two copies of the index header and the checkpoint information
	swarmWalIndexCopy   = 48    // one copy of the index header
	swarmWalIndexFirst  = 4062  // frames that the first block of the file indexes
	swarmWalIndexBlock  = 32768 // bytes of each later block
	swarmWalIndexFrames = 4096  // frames that each later block indexes
	// The reader indexes at most this many committed frames: 128 Ki frames
	// cost 512 KiB of page numbers, an eighth of the read budget. A log file
	// keeps its length when SQLite starts it again, so its physical frames
	// are not the frames in use: on 2026-12-18 OpenCode's log on the host held
	// 40,589 physical frames of 4,096-byte pages, and mxFrame was 26.
	swarmWalIndexMaxFrames = 128 << 10

	swarmWalIndexLong swarmAgyRefusal = "OpenCode write-ahead log has more committed frames than this reader indexes"

	swarmWalIndexInvalid swarmAgyRefusal = "OpenCode write-ahead log index does not match its log"
	swarmWalIndexChanged swarmAgyRefusal = "OpenCode write-ahead log index changed while it was read"
)

// indexShm maps each page to the offset of its newest committed image in the
// log, through the index of the log, and returns the database size that the
// last commit recorded. header is the log header, and valid says whether it
// passed the checks that SQLite makes on it.
func (r *swarmAgyReading) indexShm(header []byte, valid bool) (uint32, error) {
	copies := make([]byte, 2*swarmWalIndexCopy)
	if err := r.spend(len(copies)); err != nil {
		return 0, err
	}
	if err := swarmAgyReadFull(r.shm, copies, 0); err != nil {
		return 0, swarmWalIndexInvalid
	}
	first := copies[:swarmWalIndexCopy]
	if !bytes.Equal(first, copies[swarmWalIndexCopy:]) {
		// A writer is between the two copies. SQLite waits for it too.
		return 0, swarmWalIndexChanged
	}
	order := binary.NativeEndian
	native := order.Uint16([]byte{0, 1}) == 1
	sum1, sum2 := swarmAgyLogChecksum(first[:40], native)
	if order.Uint32(first) != 3007000 || first[12] != 1 || sum1 != order.Uint32(first[40:]) || sum2 != order.Uint32(first[44:]) {
		return 0, swarmWalIndexInvalid
	}
	last, pages := order.Uint32(first[16:]), order.Uint32(first[20:])
	// A log that SQLite would not take is refused, whatever the index says.
	if !valid {
		return 0, swarmWalIndexInvalid
	}
	if last == 0 {
		// No frame of the log is committed: the store file holds every page.
		return 0, nil
	}
	// The count is bounded before anything is allocated for it.
	if last > swarmWalIndexMaxFrames {
		return 0, swarmWalIndexLong
	}
	encoded := uint32(order.Uint16(first[14:]))
	size := int(encoded&0xfe00 | (encoded&1)<<16)
	stride := int64(swarmAgyLogFrame + size)
	if first[13] != header[3]&1 || size != int(binary.BigEndian.Uint32(header[8:])) ||
		!bytes.Equal(first[32:40], header[16:24]) || pages == 0 || swarmAgyLogHeader+int64(last)*stride > r.logSize {
		return 0, swarmWalIndexInvalid
	}
	if err := r.spend(4 * int(last)); err != nil {
		return 0, err
	}
	numbers := make([]byte, 4*int64(last))
	for block, done := int64(0), int64(0); done < int64(last); block++ {
		at, count := block*swarmWalIndexBlock, int64(swarmWalIndexFrames)
		if block == 0 {
			at, count = swarmWalIndexHeader, swarmWalIndexFirst
		}
		count = min(count, int64(last)-done)
		part := numbers[4*done : 4*(done+count)]
		// The page numbers were charged above; each block checks for
		// cancellation.
		if err := r.spend(0); err != nil {
			return 0, err
		}
		if err := swarmAgyReadFull(r.shm, part, at); err != nil {
			return 0, swarmWalIndexInvalid
		}
		done += count
	}
	frames := make(map[uint32]int64, min(last, pages))
	for frame := int64(0); frame < int64(last); frame++ {
		if frame%swarmWalIndexFrames == 0 {
			if err := r.ctx.Err(); err != nil {
				return 0, err
			}
		}
		page := order.Uint32(numbers[4*frame:])
		if page == 0 {
			return 0, swarmWalIndexInvalid
		}
		frames[page] = swarmAgyLogHeader + frame*stride + swarmAgyLogFrame
	}
	r.frames, r.pageSize, r.salts, r.checked = frames, size, binary.BigEndian.Uint64(header[16:]), make(map[uint32]bool)
	// The last committed frame closes a transaction and records its size.
	tail := make([]byte, swarmAgyLogFrame)
	if err := r.spend(len(tail)); err != nil {
		return 0, err
	}
	if err := swarmAgyReadFull(r.log, tail, swarmAgyLogHeader+int64(last-1)*stride); err != nil {
		return 0, err
	}
	// Its checksum is the running checksum that the index header holds.
	if binary.BigEndian.Uint32(tail) != order.Uint32(numbers[4*(last-1):]) || binary.BigEndian.Uint32(tail[4:]) != pages ||
		binary.BigEndian.Uint64(tail[8:]) != r.salts ||
		binary.BigEndian.Uint32(tail[16:]) != order.Uint32(first[24:]) || binary.BigEndian.Uint32(tail[20:]) != order.Uint32(first[28:]) {
		return 0, swarmWalIndexInvalid
	}
	return pages, nil
}

// checkFrame checks once that the frame the index names for a page carries
// that page and the log's salts.
func (r *swarmAgyReading) checkFrame(page uint32, at int64) error {
	if r.checked == nil || r.checked[page] {
		return nil
	}
	frame := make([]byte, swarmAgyLogFrame)
	if err := r.spend(len(frame)); err != nil {
		return err
	}
	if err := swarmAgyReadFull(r.log, frame, at-swarmAgyLogFrame); err != nil {
		return err
	}
	if binary.BigEndian.Uint32(frame) != page || binary.BigEndian.Uint64(frame[8:]) != r.salts {
		return swarmWalIndexInvalid
	}
	r.checked[page] = true
	return nil
}

// openShm opens the index beside a store's log read-only, without following a
// link. It must be a regular file of this user. retry reports that the client
// replaced the index during the open.
func (file swarmWindowFile) openShm(access swarmTranscriptAccess, root *os.Root) (shm *os.File, identity swarmTranscriptIdentity, reason string, retry bool) {
	name := file.relative + "-shm"
	shm, err := access.open(root, name)
	switch {
	case errors.Is(err, errSwarmTranscriptLink):
		if named, statErr := root.Lstat(name); errors.Is(statErr, os.ErrNotExist) || statErr == nil && named.Mode().IsRegular() {
			return nil, identity, "", true
		}
		return nil, identity, "OpenCode write-ahead log index could not be opened read-only", false
	case errors.Is(err, os.ErrNotExist):
		// SQLite builds the index when it opens the store; a reader that
		// writes nothing cannot.
		return nil, identity, "OpenCode write-ahead log has no index beside it", false
	case err != nil:
		return nil, identity, "OpenCode write-ahead log index could not be opened read-only", false
	}
	info, err := access.stat(shm)
	held, owned := swarmWindowFile{}.stampedOrZero(info, err)
	if !owned {
		shm.Close()
		return nil, identity, "OpenCode write-ahead log index is not a regular file of this user", false
	}
	return shm, held.identity, "", false
}

// sameShm reports whether the index that a reading used is still the file of
// that name.
func (file swarmWindowFile) sameShm(access swarmTranscriptAccess, root *os.Root, shm *os.File, identity swarmTranscriptIdentity) bool {
	info, err := access.stat(shm)
	held, owned := swarmWindowFile{}.stampedOrZero(info, err)
	named, nameErr := root.Lstat(file.relative + "-shm")
	return owned && nameErr == nil && held.identity == identity && os.SameFile(named, info)
}

func (file swarmWindowFile) stampedOrZero(info os.FileInfo, err error) (swarmTranscriptStamp, bool) {
	if err != nil {
		return swarmTranscriptStamp{}, false
	}
	return file.stamped(info)
}

// indexStamp identifies an index and holds both copies of its header.
func (file swarmWindowFile) indexStamp(access swarmTranscriptAccess, shm *os.File, input io.ReaderAt) (string, string) {
	info, err := access.stat(shm)
	held, owned := swarmWindowFile{}.stampedOrZero(info, err)
	if !owned {
		return "", "OpenCode write-ahead log index is not a regular file of this user"
	}
	copies := make([]byte, 2*swarmWalIndexCopy)
	if swarmAgyReadFull(input, copies, 0) != nil {
		return "", string(swarmWalIndexInvalid)
	}
	return fmt.Sprintf("%d:%d:", held.identity.device, held.identity.inode) + string(copies), ""
}

// sameLog reports whether the name of a store's log still names the log that
// was opened, or still names nothing when none was there.
func (file swarmWindowFile) sameLog(access swarmTranscriptAccess, root *os.Root, log *os.File) bool {
	named, err := root.Lstat(file.relative + "-wal")
	if log == nil {
		return errors.Is(err, os.ErrNotExist)
	}
	opened, statErr := access.stat(log)
	return err == nil && statErr == nil && os.SameFile(named, opened)
}
