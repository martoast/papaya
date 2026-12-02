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

	// injectWriteErr is a test-only failure-injection hook called before writing
	// a log record ("intent", "written", "write_failed", "stdout", "event").
	injectWriteErr func(step string) error

	mu            sync.Mutex
	segments      []segmentFile
	curFile       *os.File
	curSize       int64
	lastSeq       int64
	lastSeqAtomic atomic.Int64
	writes        map[string]writeRecord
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
	}

	for _, seg := range segs {
		if err := l.scanSegment(filepath.Join(dir, seg.name)); err != nil {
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
	writeStdin func(unredacted []byte) error,
) (hubLine runner.Line, outcomeLine runner.Line, existing writeRecord, incomingHash string, deduped bool, authErr error, stdinErr error, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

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

	// Re-check authority right before final stdin dispatch. If ownership was
	// lost between intent log and dispatch, mark write_failed and abort.
	if checkAuthority != nil {
		if authErr = checkAuthority(); authErr != nil {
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

func (l *EventLog) appendLocked(step string, rec runner.Line, fsync bool) (runner.Line, error) {
	if l.injectWriteErr != nil {
		if err := l.injectWriteErr(step); err != nil {
			return runner.Line{}, err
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
			return runner.Line{}, err
		}
	}

	n, err := l.curFile.Write(encoded)
	if err != nil {
		return runner.Line{}, fmt.Errorf("write log record: %w", err)
	}
	if fsync {
		if err := l.curFile.Sync(); err != nil {
			return runner.Line{}, fmt.Errorf("fsync log record: %w", err)
		}
	}
	l.curSize += int64(n)
	l.lastSeq = seq
	l.lastSeqAtomic.Store(seq)
	return rec, nil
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

	for _, seg := range segs[startIdx:] {
		if maxSeq > 0 && seg.firstSeq > maxSeq {
			break
		}
		done, err := replaySegmentUpTo(filepath.Join(l.dir, seg.name), afterSeq, maxSeq, fn)
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	return nil
}

func (l *EventLog) scanSegment(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes+4096)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if oversize || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var rec runner.Line
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if rec.Seq > l.lastSeq {
			l.lastSeq = rec.Seq
		}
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
			if json.Unmarshal(rec.Line, &ev) == nil && ev.ID != "" {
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

func replaySegmentUpTo(path string, afterSeq, maxSeq int64, fn func(runner.Line) error) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes+4096)
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if oversize || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var rec runner.Line
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if rec.Seq <= afterSeq {
			continue
		}
		if maxSeq > 0 && rec.Seq > maxSeq {
			return true, nil
		}
		if err := fn(rec); err != nil {
			return false, err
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
			return nil, false, readErr
		}
		if !oversize {
			if len(buf)+len(frag) > limit {
				oversize = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(readErr, io.EOF) && len(buf) == 0 && !oversize {
			return nil, false, io.EOF
		}
		if oversize {
			return nil, true, nil
		}
		buf = bytes.TrimRight(buf, "\r\n")
		return buf, false, nil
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
