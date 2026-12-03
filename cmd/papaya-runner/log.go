package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	defaultMaxSegmentBytes = 16 << 20 // 16 MB per segment (docs/chat/10-performance-memory.md)
	segmentPrefix          = "events."
	segmentSuffix          = ".ndjson"
)

// writeRecord tracks a hub write's durable state across restarts (12 R1).
type writeRecord struct {
	Seq         int64
	Proc        string
	State       string // "logged" | "written" | "write_failed"
	PayloadHash string // sha256 hex of compact redacted payload
}

type segmentFile struct {
	firstSeq int64
	name     string
}

// EventLog manages segmented append-only NDJSON event files for one thread.
// Its mutex is the single causal append lock (12 Part 5 R1): a hub write holds
// it across logging the hub line, writing to agent stdin, and logging the
// "written" (or "write_failed") event, so no agent stdout line can be appended
// ahead of the written record that caused it.
type EventLog struct {
	dir             string
	maxSegmentBytes int64

	// Test-only failure-injection hooks:
	// - injectWriteErr fires before writing bytes.
	// - injectSyncErr fires AFTER bytes have been written to curFile, before/during Sync.
	injectWriteErr func(step string) error
	injectSyncErr  func(step string) error

	mu            sync.Mutex
	segments      []segmentFile
	curFile       *os.File
	curSize       int64
	lastSeq       int64
	lastSeqAtomic atomic.Int64
	writes        map[string]writeRecord
	procStartSeq  map[string]int64
	quarantined   bool
	quarantineErr error
}

// OpenEventLog opens or initializes the segmented log in dir, scanning existing
// segments to recover lastSeq and previously applied hub write IDs.
func OpenEventLog(dir string, maxSegmentBytes int64) (*EventLog, error) {
	if maxSegmentBytes <= 0 {
		maxSegmentBytes = defaultMaxSegmentBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create thread dir: %w", err)
	}

	segs, err := listSegments(dir)
	if err != nil {
		return nil, err
	}

	l := &EventLog{
		dir:             dir,
		maxSegmentBytes: maxSegmentBytes,
		segments:        segs,
		writes:          make(map[string]writeRecord),
		procStartSeq:    make(map[string]int64),
	}

	for i, seg := range segs {
		isLast := i == len(segs)-1
		if err := l.scanSegment(filepath.Join(dir, seg.name), isLast); err != nil {
			return nil, fmt.Errorf("scan %s: %w", seg.name, err)
		}
	}
	l.lastSeqAtomic.Store(l.lastSeq)

	if len(segs) > 0 {
		lastPath := filepath.Join(dir, segs[len(segs)-1].name)
		f, err := os.OpenFile(lastPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open last segment: %w", err)
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		l.curFile = f
		l.curSize = info.Size()
	}

	return l, nil
}

// Close closes the active segment file.
func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.curFile != nil {
		err := l.curFile.Close()
		l.curFile = nil
		return err
	}
	return nil
}

// LastSeq returns the highest sequence number stored in the log (lock-free).
func (l *EventLog) LastSeq() int64 {
	return l.lastSeqAtomic.Load()
}

// WriteRecord returns the durable state of writeID if present in the log.
func (l *EventLog) WriteRecord(writeID string) (writeRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.writes[writeID]
	return rec, ok
}

// canonicalPayloadHash normalizes JSON formatting and returns its SHA-256 hex
// digest so retries with the same write ID can be verified for payload match
// both in-memory and after log recovery.
func canonicalPayloadHash(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) == nil {
		sum := sha256.Sum256(buf.Bytes())
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(bytes.TrimSpace(raw))
	return hex.EncodeToString(sum[:])
}

// Append writes a non-hub-write line (agent stdout or runner lifecycle event).
func (l *EventLog) Append(src runner.LineSource, proc string, raw json.RawMessage, fsync bool) (runner.Line, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	step := "stdout"
	if src == runner.SrcRunner {
		step = "event"
	}
	return l.appendLocked(step, runner.Line{
		Src:  src,
		Proc: proc,
		Line: raw,
	}, fsync)
}

// AppendEvent appends a typed runner.Event as a SrcRunner line.
func (l *EventLog) AppendEvent(ev runner.Event, fsync bool) (runner.Line, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return runner.Line{}, err
	}
	return l.Append(runner.SrcRunner, ev.Proc, raw, fsync)
}

// AppendHubWriteCausal executes the full R1 causal write sequence under the
// single append lock:
//  1. Verify writer authority (linearized under l.mu).
//  2. Dedupe by writeID (including across runner restarts), returning the
//     stored record and incoming payload hash so the caller can enforce exact
//     proc, payload, and durable "written" state before ACKing.
//  3. Append redacted SrcHub line with {ID, Proc} and fsync.
//  4. Re-verify writer authority right before stdin dispatch, then call
//     writeStdin(unredacted) (bounded by 30 s deadline, unblocked by Stop).
//  5. Append EventWritten (or EventWriteFailed) and fsync.
//
// Because l.mu is held across steps 1–5, agent stdout lines caused by this write
// cannot be appended before EventWritten.
func (l *EventLog) AppendHubWriteCausal(
	writeID, proc string,
	raw json.RawMessage,
	redact []string,
	checkAuthority func() error,
	reserveDispatch func() (release func(), err error),
	writeStdin func(unredacted []byte) error,
) (hubLine runner.Line, outcomeLine runner.Line, existing writeRecord, incomingHash string, deduped bool, authErr error, stdinErr error, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.quarantined {
		return runner.Line{}, runner.Line{}, writeRecord{}, "", false, nil, nil, fmt.Errorf("event log quarantined: %w", l.quarantineErr)
	}

	if checkAuthority != nil {
		if authErr = checkAuthority(); authErr != nil {
			return runner.Line{}, runner.Line{}, writeRecord{}, "", false, authErr, nil, nil
		}
	}

	stored := raw
	if len(redact) > 0 {
		stored = redactJSONPointers(raw, redact)
	}
	incomingHash = canonicalPayloadHash(stored)

	if writeID != "" {
		if rec, ok := l.writes[writeID]; ok {
			return runner.Line{Seq: rec.Seq, Src: runner.SrcHub, ID: writeID, Proc: rec.Proc},
				runner.Line{}, rec, incomingHash, true, nil, nil, nil
		}
	}

	hubLine, err = l.appendLocked("intent", runner.Line{
		Src:  runner.SrcHub,
		ID:   writeID,
		Proc: proc,
		Line: stored,
	}, true)
	if err != nil {
		return runner.Line{}, runner.Line{}, writeRecord{}, incomingHash, false, nil, nil, err
	}
	if writeID != "" {
		l.writes[writeID] = writeRecord{
			Seq:         hubLine.Seq,
			Proc:        proc,
			State:       "logged",
			PayloadHash: incomingHash,
		}
	}

	// Atomically verify writer authority and reserve stdin dispatch under the
	// takeover boundary so a higher-generation takeover cannot overtake this
	// write after the check (B2 BLOCKING 1).
	var releaseDispatch func()
	if reserveDispatch != nil {
		releaseDispatch, authErr = reserveDispatch()
		if authErr != nil {
			evRaw, _ := json.Marshal(runner.Event{
				Event: runner.EventWriteFailed,
				ID:    writeID,
				Proc:  proc,
				Error: authErr.Error(),
			})
			outcomeLine, err = l.appendLocked("write_failed", runner.Line{
				Src:  runner.SrcRunner,
				Proc: proc,
				Line: evRaw,
			}, true)
			if writeID != "" && err == nil {
				l.writes[writeID] = writeRecord{
					Seq:         hubLine.Seq,
					Proc:        proc,
					State:       "write_failed",
					PayloadHash: incomingHash,
				}
			}
			return hubLine, outcomeLine, l.writes[writeID], incomingHash, false, authErr, nil, err
		}
	}

	stdinErr = writeStdin(raw)
	if releaseDispatch != nil {
		releaseDispatch()
	}
	if stdinErr != nil {
		evRaw, _ := json.Marshal(runner.Event{
			Event: runner.EventWriteFailed,
			ID:    writeID,
			Proc:  proc,
			Error: stdinErr.Error(),
		})
		outcomeLine, err = l.appendLocked("write_failed", runner.Line{
			Src:  runner.SrcRunner,
			Proc: proc,
			Line: evRaw,
		}, true)
		if writeID != "" && err == nil {
			l.writes[writeID] = writeRecord{
				Seq:         hubLine.Seq,
				Proc:        proc,
				State:       "write_failed",
				PayloadHash: incomingHash,
			}
		}
		return hubLine, outcomeLine, l.writes[writeID], incomingHash, false, nil, stdinErr, err
	}

	evRaw, _ := json.Marshal(runner.Event{
		Event: runner.EventWritten,
		ID:    writeID,
		Proc:  proc,
	})
	outcomeLine, err = l.appendLocked("written", runner.Line{
		Src:  runner.SrcRunner,
		Proc: proc,
		Line: evRaw,
	}, true)
	if err != nil {
		return hubLine, runner.Line{}, l.writes[writeID], incomingHash, false, nil, nil, err
	}
	if writeID != "" {
		l.writes[writeID] = writeRecord{
			Seq:         hubLine.Seq,
			Proc:        proc,
			State:       "written",
			PayloadHash: incomingHash,
		}
	}
	return hubLine, outcomeLine, l.writes[writeID], incomingHash, false, nil, nil, nil
}

func (l *EventLog) quarantineLocked(err error) error {
	l.quarantined = true
	l.quarantineErr = err
	if l.curFile != nil {
		_ = l.curFile.Close()
		l.curFile = nil
	}
	return err
}

func (l *EventLog) appendLocked(step string, rec runner.Line, fsync bool) (runner.Line, error) {
	if l.quarantined {
		return runner.Line{}, fmt.Errorf("event log quarantined: %w", l.quarantineErr)
	}
	if l.injectWriteErr != nil {
		if err := l.injectWriteErr(step); err != nil {
			return runner.Line{}, l.quarantineLocked(err)
		}
	}
	if !json.Valid(rec.Line) {
		wrapped, _ := json.Marshal(map[string]string{"raw": string(rec.Line)})
		rec.Line = wrapped
	}

	seq := l.lastSeq + 1
	now := time.Now().UnixMilli()
	rec.Seq = seq
	rec.Time = now

	encoded, err := json.Marshal(rec)
	if err != nil {
		return runner.Line{}, fmt.Errorf("marshal log record: %w", err)
	}
	encoded = append(encoded, '\n')

	if l.curFile == nil || (l.curSize > 0 && l.curSize+int64(len(encoded)) > l.maxSegmentBytes) {
		if err := l.rotateLocked(seq); err != nil {
			return runner.Line{}, l.quarantineLocked(err)
		}
	}

	n, err := l.curFile.Write(encoded)
	if err != nil {
		return runner.Line{}, l.quarantineLocked(fmt.Errorf("write log record: %w", err))
	}
	if l.injectSyncErr != nil {
		if serr := l.injectSyncErr(step); serr != nil {
			return runner.Line{}, l.quarantineLocked(serr)
		}
	}
	if fsync {
		if err := l.curFile.Sync(); err != nil {
			return runner.Line{}, l.quarantineLocked(fmt.Errorf("fsync log record: %w", err))
		}
	}
	l.curSize += int64(n)
	l.lastSeq = seq
	l.lastSeqAtomic.Store(seq)
	if rec.Src == runner.SrcRunner {
		var ev runner.Event
		if json.Unmarshal(rec.Line, &ev) == nil && ev.Event == runner.EventStart && ev.Proc != "" {
			if _, ok := l.procStartSeq[ev.Proc]; !ok {
				l.procStartSeq[ev.Proc] = seq
			}
		}
	}
	return rec, nil
}

// ResumeSeqFor returns the sequence number of the EventStart record for the
// process that the first line with afterSeq < seq <= watermark belongs to
// (0 if no such line exists or its process has no start record).
func (l *EventLog) ResumeSeqFor(afterSeq, watermark int64) int64 {
	var firstProc string
	errStop := errors.New("found")
	_ = l.ReplayUpTo(afterSeq, watermark, func(line runner.Line) error {
		firstProc = line.Proc
		return errStop
	})
	if firstProc == "" {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.procStartSeq[firstProc]
}

func (l *EventLog) rotateLocked(firstSeq int64) error {
	if l.curFile != nil {
		if err := l.curFile.Close(); err != nil {
			return err
		}
		l.curFile = nil
	}
	name := fmt.Sprintf("%s%d%s", segmentPrefix, firstSeq, segmentSuffix)
	f, err := os.OpenFile(filepath.Join(l.dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("create segment %s: %w", name, err)
	}
	l.curFile = f
	l.curSize = 0
	l.segments = append(l.segments, segmentFile{firstSeq: firstSeq, name: name})
	return nil
}

// Replay invokes fn for every stored line with seq > afterSeq, skipping segments
// that cannot contain matching lines. Never holds the append lock while reading
// files or calling fn.
func (l *EventLog) Replay(afterSeq int64, fn func(runner.Line) error) error {
	return l.ReplayUpTo(afterSeq, 0, fn)
}

// ReplayUpTo invokes fn for every stored line with afterSeq < seq <= maxSeq
// (or all seq > afterSeq when maxSeq <= 0). Snapshots segment metadata under
// l.mu and performs all file I/O and callback invocations with no lock held.
func (l *EventLog) ReplayUpTo(afterSeq, maxSeq int64, fn func(runner.Line) error) error {
	if maxSeq > 0 && afterSeq >= maxSeq {
		return nil
	}

	l.mu.Lock()
	segs := append([]segmentFile(nil), l.segments...)
	l.mu.Unlock()

	if len(segs) == 0 {
		return nil
	}

	startIdx := 0
	for i, seg := range segs {
		if seg.firstSeq <= afterSeq+1 {
			startIdx = i
		} else {
			break
		}
	}

	var prevSeq int64
	if afterSeq > 0 {
		prevSeq = afterSeq
	}
	for _, seg := range segs[startIdx:] {
		if maxSeq > 0 && seg.firstSeq > maxSeq {
			break
		}
		done, nextPrev, err := replaySegmentUpTo(filepath.Join(l.dir, seg.name), afterSeq, maxSeq, prevSeq, fn)
		if err != nil {
			return err
		}
		prevSeq = nextPrev
		if done {
			break
		}
	}
	if maxSeq > 0 && prevSeq < maxSeq {
		return fmt.Errorf("event log gap: expected seq up to %d, reached %d", maxSeq, prevSeq)
	}
	return nil
}

// ReadLastSeqReadOnly inspects the latest event log segment in dir strictly
// read-only (never creating files, writing log.id, or truncating torn tails)
// so callers like `papaya-runner list` running outside runner.lock can never
// modify or repair a live segment during a concurrent daemon append.
func ReadLastSeqReadOnly(dir string) int64 {
	segs, err := listSegments(dir)
	if err != nil || len(segs) == 0 {
		return 0
	}
	var lastSeq int64
	for i := len(segs) - 1; i >= 0; i-- {
		path := filepath.Join(dir, segs[i].name)
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		r := bufio.NewReaderSize(f, 64*1024)
		for {
			// Use the bounded reader so an oversized or damaged segment cannot
			// allocate in proportion to its size, and require a terminating
			// '\n' so an unterminated final record is ignored even when its
			// bytes parse as valid JSON.
			raw, oversize, terminated, rerr := readLineLimitedEx(r, runner.MaxLineBytes+4096)
			if rerr != nil || oversize || !terminated {
				break
			}
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				continue
			}
			var rec runner.Line
			if json.Unmarshal(trimmed, &rec) != nil || rec.Seq <= 0 {
				break
			}
			if rec.Seq > lastSeq {
				lastSeq = rec.Seq
			}
		}
		_ = f.Close()
		if lastSeq > 0 {
			return lastSeq
		}
	}
	return lastSeq
}

// scanSegment reads and validates one segment file on open/restart:
//   - Sequences must be strictly contiguous (expected = l.lastSeq + 1);
//     repeated or missing sequences fail OpenEventLog.
//   - A torn tail (incomplete/corrupt trailing bytes at EOF of the LAST segment)
//     is cleanly truncated back to lastValidOffset and synced so subsequent
//     appends cannot collide with or follow corrupt bytes. Earlier records
//     (including logged-only hub writes) remain intact with unknown delivery.
//   - Any malformed record before EOF or in a non-final segment fails OpenEventLog.
func (l *EventLog) scanSegment(path string, isLast bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	fileSize := info.Size()

	var offset int64
	var lastValidOffset int64
	needTruncate := false

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		lineBytes, readErr := r.ReadBytes('\n')
		if len(lineBytes) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		hasNewline := len(lineBytes) > 0 && lineBytes[len(lineBytes)-1] == '\n'
		lineLen := int64(len(lineBytes))
		atEOF := errors.Is(readErr, io.EOF) || offset+lineLen >= fileSize

		if readErr != nil && !errors.Is(readErr, io.EOF) {
			f.Close()
			return readErr
		}
		if len(lineBytes) > runner.MaxLineBytes+4096 {
			f.Close()
			return fmt.Errorf("corrupt log: record exceeds max size at offset %d", offset)
		}

		trimmed := bytes.TrimSpace(lineBytes)
		if len(trimmed) == 0 {
			if hasNewline {
				offset += lineLen
				lastValidOffset = offset
				continue
			}
			if isLast && atEOF {
				needTruncate = true
				break
			}
			f.Close()
			return fmt.Errorf("corrupt log: empty non-terminated line at offset %d", offset)
		}

		var rec runner.Line
		uerr := json.Unmarshal(trimmed, &rec)
		if !hasNewline || uerr != nil {
			if isLast && atEOF {
				// Torn tail at EOF of the last segment: truncate back to lastValidOffset.
				needTruncate = true
				break
			}
			f.Close()
			return fmt.Errorf("corrupt log record at offset %d: %v", offset, uerr)
		}

		expectedSeq := l.lastSeq + 1
		if rec.Seq != expectedSeq {
			f.Close()
			return fmt.Errorf("log sequence discontinuity at offset %d: got seq %d, expected %d", offset, rec.Seq, expectedSeq)
		}
		l.lastSeq = rec.Seq
		offset += lineLen
		lastValidOffset = offset

		switch rec.Src {
		case runner.SrcHub:
			if rec.ID != "" {
				if _, exists := l.writes[rec.ID]; !exists {
					l.writes[rec.ID] = writeRecord{
						Seq:         rec.Seq,
						Proc:        rec.Proc,
						State:       "logged",
						PayloadHash: canonicalPayloadHash(rec.Line),
					}
				}
			}
		case runner.SrcRunner:
			var ev runner.Event
			if json.Unmarshal(rec.Line, &ev) == nil {
				if ev.Event == runner.EventStart && ev.Proc != "" {
					if _, ok := l.procStartSeq[ev.Proc]; !ok {
						l.procStartSeq[ev.Proc] = rec.Seq
					}
				}
				if ev.ID != "" {
					prev := l.writes[ev.ID]
					if prev.Seq == 0 {
						prev.Seq = rec.Seq
					}
					if ev.Proc != "" {
						prev.Proc = ev.Proc
					}
					switch ev.Event {
					case runner.EventWritten:
						prev.State = "written"
						l.writes[ev.ID] = prev
					case runner.EventWriteFailed:
						prev.State = "write_failed"
						l.writes[ev.ID] = prev
					}
				}
			}
		}
	}
	f.Close()

	if needTruncate {
		tf, err := os.OpenFile(path, os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("truncate torn tail %s: %w", path, err)
		}
		if err := tf.Truncate(lastValidOffset); err != nil {
			tf.Close()
			return fmt.Errorf("truncate torn tail %s: %w", path, err)
		}
		if err := tf.Sync(); err != nil {
			tf.Close()
			return fmt.Errorf("sync truncated tail %s: %w", path, err)
		}
		if err := tf.Close(); err != nil {
			return err
		}
	}
	return nil
}

func replaySegmentUpTo(path string, afterSeq, maxSeq, prevSeq int64, fn func(runner.Line) error) (bool, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, prevSeq, nil
		}
		return false, prevSeq, err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes+4096)
		if errors.Is(err, io.EOF) {
			return false, prevSeq, nil
		}
		if err != nil {
			return false, prevSeq, err
		}
		if oversize {
			return false, prevSeq, errors.New("corrupt log: oversize record during replay")
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var rec runner.Line
		if err := json.Unmarshal(raw, &rec); err != nil {
			return false, prevSeq, fmt.Errorf("corrupt log record during replay: %w", err)
		}
		if rec.Seq <= afterSeq {
			continue
		}
		if maxSeq > 0 && rec.Seq > maxSeq {
			return true, prevSeq, nil
		}
		if prevSeq > 0 && rec.Seq != prevSeq+1 {
			return false, prevSeq, fmt.Errorf("event log sequence gap during replay: got %d after %d", rec.Seq, prevSeq)
		}
		prevSeq = rec.Seq
		if err := fn(rec); err != nil {
			return false, prevSeq, err
		}
	}
}

func listSegments(dir string) ([]segmentFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var segs []segmentFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, segmentPrefix) || !strings.HasSuffix(name, segmentSuffix) {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, segmentPrefix), segmentSuffix)
		seq, err := strconv.ParseInt(mid, 10, 64)
		if err != nil || seq < 1 {
			continue
		}
		segs = append(segs, segmentFile{firstSeq: seq, name: name})
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].firstSeq < segs[j].firstSeq })
	return segs, nil
}

// readLineLimited reads a single '\n'-terminated line up to limit bytes without
// buffering unbounded input. If a line exceeds limit bytes, the remainder of
// that line is discarded and oversize=true is returned.
func readLineLimited(r *bufio.Reader, limit int) (line []byte, oversize bool, err error) {
	line, oversize, _, err = readLineLimitedEx(r, limit)
	return line, oversize, err
}

// readLineLimitedEx is readLineLimited with terminated reporting whether the
// line ended with '\n' (as opposed to hitting io.EOF without a newline).
func readLineLimitedEx(r *bufio.Reader, limit int) (line []byte, oversize bool, terminated bool, err error) {
	var buf []byte
	for {
		frag, readErr := r.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			if !oversize {
				if len(buf)+len(frag) > limit {
					oversize = true
					buf = nil
				} else {
					buf = append(buf, frag...)
				}
			}
			continue
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, false, false, readErr
		}
		hasNL := len(frag) > 0 && frag[len(frag)-1] == '\n'
		if !oversize {
			if len(buf)+len(frag) > limit {
				oversize = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(readErr, io.EOF) && len(buf) == 0 && !oversize {
			return nil, false, false, io.EOF
		}
		if oversize {
			return nil, true, hasNL, nil
		}
		buf = bytes.TrimRight(buf, "\r\n")
		return buf, false, hasNL, nil
	}
}

// redactJSONPointers replaces values at each RFC 6901 JSON Pointer path with
// "[redacted]". Unknown paths or non-object inputs are left unchanged.
func redactJSONPointers(raw json.RawMessage, paths []string) json.RawMessage {
	if len(paths) == 0 {
		return raw
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw
	}
	changed := false
	for _, p := range paths {
		if setPointer(&doc, p, "[redacted]") {
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func setPointer(doc *any, pointer string, val any) bool {
	if pointer == "" || !strings.HasPrefix(pointer, "/") {
		return false
	}
	parts := strings.Split(pointer[1:], "/")
	for i := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(parts[i], "~1", "/"), "~0", "~")
	}

	cur := *doc
	for i := 0; i < len(parts)-1; i++ {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[parts[i]]
			if !ok {
				return false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(parts[i])
			if err != nil || idx < 0 || idx >= len(node) {
				return false
			}
			cur = node[idx]
		default:
			return false
		}
	}

	last := parts[len(parts)-1]
	switch node := cur.(type) {
	case map[string]any:
		if _, ok := node[last]; !ok {
			return false
		}
		node[last] = val
		return true
	case []any:
		idx, err := strconv.Atoi(last)
		if err != nil || idx < 0 || idx >= len(node) {
			return false
		}
		node[idx] = val
		return true
	default:
		return false
	}
}
