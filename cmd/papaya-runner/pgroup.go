package main

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// runTokenEnv names the environment variable that carries the per-launch
// random token. The runner sets it for the agent; every descendant inherits
// it, and it can be read from outside through /proc/<pid>/environ by the same
// user. It is the one property of the agent's process group that an
// unrelated group cannot share after pid reuse or a reboot, so the stop
// fallback uses it to prove ownership before it signals a group whose leader
// has already exited.
const runTokenEnv = "PAPAYA_RUN_TOKEN"

// errNoProcFS is returned by the process source on platforms without /proc.
// There, group membership and ownership cannot be inspected, so callers must
// treat any existing group as unverifiable.
var errNoProcFS = errors.New("process table not inspectable on this platform")

// procSource is the process-table view used to inspect and verify a process
// group. It is a struct of functions so tests can simulate denied, malformed
// or foreign records without depending on the host's process table.
type procSource struct {
	// probeGroup is kill(-pgid, 0): nil or EPERM means the group exists,
	// ESRCH means it does not.
	probeGroup func(pgid int) error
	// listPIDs lists every pid currently visible in the process table.
	listPIDs func() ([]int, error)
	// readStat returns the raw contents of /proc/<pid>/stat.
	readStat func(pid int) ([]byte, error)
	// readEnviron returns the raw NUL-separated /proc/<pid>/environ.
	readEnviron func(pid int) ([]byte, error)
	// bootID returns the current boot id, or "" when unknown.
	bootID func() string
}

// procFS is the process source used by the runner. Tests replace it.
var procFS = hostProcSource()

func hostProcSource() procSource {
	return procSource{
		probeGroup: func(pgid int) error { return syscall.Kill(-pgid, 0) },
		listPIDs: func() ([]int, error) {
			if runtime.GOOS != "linux" {
				return nil, errNoProcFS
			}
			entries, err := os.ReadDir("/proc")
			if err != nil {
				return nil, err
			}
			pids := make([]int, 0, len(entries))
			for _, e := range entries {
				if pid, err := strconv.Atoi(e.Name()); err == nil && pid > 0 {
					pids = append(pids, pid)
				}
			}
			return pids, nil
		},
		readStat: func(pid int) ([]byte, error) {
			if runtime.GOOS != "linux" {
				return nil, errNoProcFS
			}
			return os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		},
		readEnviron: func(pid int) ([]byte, error) {
			if runtime.GOOS != "linux" {
				return nil, errNoProcFS
			}
			return os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		},
		bootID: currentBootID,
	}
}

// procStat is the subset of /proc/<pid>/stat the runner needs.
type procStat struct {
	state string // field 3
	pgid  int    // field 5
	start uint64 // field 22, clock ticks since boot
}

func (s procStat) dead() bool { return s.state == "Z" || s.state == "X" }

// parseProcStat parses /proc/<pid>/stat. The command name (field 2) may
// contain spaces and parentheses, so fields are taken after the last ')'.
func parseProcStat(raw []byte) (procStat, error) {
	idx := bytes.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return procStat{}, errors.New("malformed stat record")
	}
	fields := strings.Fields(string(raw[idx+2:]))
	// fields[0] is field 3 (state); field N is fields[N-3].
	if len(fields) < 20 {
		return procStat{}, errors.New("short stat record")
	}
	pgid, err := strconv.Atoi(fields[2])
	if err != nil {
		return procStat{}, fmt.Errorf("stat pgid: %w", err)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return procStat{}, fmt.Errorf("stat start time: %w", err)
	}
	return procStat{state: fields[0], pgid: pgid, start: start}, nil
}

// groupScanState is the outcome of scanning a process group, as used by the
// daemon's drain check.
type groupScanState int

const (
	// groupEmpty is concluded only from conclusive evidence: the kernel
	// reports no such group (ESRCH) before or after the listing, or the
	// group exists, the listing was complete and every member seen is a
	// zombie. Zombies hold no resources and cannot run; they only wait to be
	// reaped, so a zombie-only group has drained.
	groupEmpty groupScanState = iota
	// groupAlive: the listing was complete and at least one non-zombie
	// member was positively observed.
	groupAlive
	// groupUnknown: the group exists but the evidence cannot settle it
	// (records denied, malformed or vanished during the listing, no /proc,
	// or no member visible at all). Never "empty".
	groupUnknown
)

type groupMember struct {
	pid   int
	start uint64
}

// groupScan keeps liveness and completeness as separate facts, so no caller
// can derive "owned" or "drained" from a partial view of the group.
type groupScan struct {
	// exists is false only when the kernel reported ESRCH for the group,
	// before or after the listing: that is the one conclusive "no group".
	exists bool
	// members are the non-zombie members observed.
	members []groupMember
	// zombies counts members observed in state Z or X.
	zombies int
	// gap explains why the view is incomplete in a way a retry is unlikely
	// to cure (denied or malformed records, no process table, probe error).
	gap string
	// changed is set when a listed record vanished before it could be read.
	// That pid might have been a member that forked a child the listing
	// missed, so the view is incomplete, but a re-scan may settle it.
	changed bool
}

// complete reports whether every listed record was read and parsed.
func (s groupScan) complete() bool { return s.gap == "" && !s.changed }

// state reduces the scan to the drain-check outcome.
func (s groupScan) state() groupScanState {
	switch {
	case !s.exists:
		return groupEmpty
	case !s.complete():
		return groupUnknown
	case len(s.members) > 0:
		return groupAlive
	case s.zombies > 0:
		// Zombies hold no resources and cannot act; the group has drained.
		return groupEmpty
	default:
		// The kernel says the group exists yet no member is visible (for
		// example processes hidden from this view): nothing is proven.
		return groupUnknown
	}
}

// reason explains a groupUnknown outcome.
func (s groupScan) reason() string {
	switch {
	case s.gap != "":
		return s.gap
	case s.changed:
		return "process table changed during inspection and the group still exists"
	default:
		return "group exists but none of its members is visible"
	}
}

// probeGone reports whether the kernel says group pgid does not exist. Any
// answer other than ESRCH (nil, EPERM, or an unexpected error) leaves the
// group possibly present.
func probeGone(src procSource, pgid int) bool {
	return errors.Is(src.probeGroup(pgid), syscall.ESRCH)
}

// scanGroup inspects process group pgid: probe, list, probe again. The second
// probe is what lets a group that drained during the listing be reported
// gone; a positive second probe never turns an incomplete or empty listing
// into "empty".
func scanGroup(src procSource, pgid int) groupScan {
	if pgid <= 0 {
		return groupScan{}
	}
	scan := groupScan{exists: true}
	if err := src.probeGroup(pgid); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return groupScan{}
		}
		if !errors.Is(err, syscall.EPERM) {
			scan.gap = fmt.Sprintf("probe group: %v", err)
		}
	}
	if scan.gap == "" {
		scan.listMembers(src, pgid)
	}
	if probeGone(src, pgid) {
		return groupScan{}
	}
	return scan
}

// listMembers fills members, zombies, gap and changed from the process table.
func (scan *groupScan) listMembers(src procSource, pgid int) {
	pids, err := src.listPIDs()
	if err != nil {
		scan.gap = fmt.Sprintf("list processes: %v", err)
		return
	}
	for _, pid := range pids {
		raw, err := src.readStat(pid)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				scan.changed = true
				continue
			}
			scan.gap = fmt.Sprintf("read stat of pid %d: %v", pid, err)
			continue
		}
		st, err := parseProcStat(raw)
		if err != nil {
			scan.gap = fmt.Sprintf("pid %d: %v", pid, err)
			continue
		}
		if st.pgid != pgid {
			continue
		}
		if st.dead() {
			scan.zombies++
		} else {
			scan.members = append(scan.members, groupMember{pid: pid, start: st.start})
		}
	}
}

// pgidAlive reports whether process group pgid may still have live members.
// It fails safe: only conclusive evidence (see groupEmpty) counts as drained.
func pgidAlive(pgid int) bool {
	return scanGroup(procFS, pgid).state() != groupEmpty
}

// groupVerdict is the outcome of verifying that the recorded agent's process
// group is still ours.
type groupVerdict int

const (
	// verdictGone: the group has conclusively drained (see groupEmpty).
	verdictGone groupVerdict = iota
	// verdictEarlierBoot: meta was written in an earlier boot; nothing of
	// ours survives a reboot, so the group id now names someone else's
	// processes, if anyone's. Never signal; the old agent is gone.
	verdictEarlierBoot
	// verdictOwned: the scan was complete, live members exist and every one
	// was proven ours.
	verdictOwned
	// verdictUnverified: a group exists that cannot be proven ours. Never
	// signal it and never report stopped.
	verdictUnverified
	// verdictChanging: membership changed during inspection (a record or a
	// member vanished) and a fresh probe still finds the group. Treated as
	// unverified for signalling and confirmation; a caller may re-check
	// within its own deadline, but must never read it as "gone".
	verdictChanging
)

// verifyAgentGroup decides whether the process group recorded in m still
// belongs to that launch. The scan must be complete, and every live member
// must, in the recorded boot, carry the recorded group id, have started no
// earlier than the recorded leader, and carry the launch's run token in its
// initial environment.
//
// Why this is sufficient on Linux: the kernel does not hand out a pid while
// a process group with that id still exists, so as long as one of our
// members survives the numeric id stays ours. Once the group drains the id
// may be reused; a reused group's members either started before our leader
// (impossible for our descendants) or lack the token (randomly generated per
// launch, stored only in a 0600 meta.json). A process that cleared its
// environment fails the token check and makes the group unverified, which is
// the safe direction.
//
// Residual race, not closed here: between this check and the caller's
// kill(-pgid) the group could drain and its id be reallocated to another
// group, or a verified member could fork a child that execs with a cleared
// environment. The first needs a full pid wraparound inside that interval.
// Only a kernel-managed scope (a cgroup) or verified process handles would
// remove it; see the stop fallback in main.go.
func verifyAgentGroup(src procSource, m Meta) (groupVerdict, string) {
	if m.AgentPID <= 0 {
		return verdictUnverified, "invalid agent pid in meta"
	}
	cur := src.bootID()
	if m.BootID != "" && cur != "" && m.BootID != cur {
		return verdictEarlierBoot, ""
	}
	scan := scanGroup(src, m.AgentPID)
	if !scan.exists {
		return verdictGone, ""
	}
	// Incompleteness is decided before any member is considered: a valid
	// visible member says nothing about a record that could not be read.
	if scan.gap != "" {
		return verdictUnverified, scan.gap
	}
	if len(scan.members) == 0 {
		switch {
		case scan.changed:
			return verdictChanging, scan.reason()
		case scan.zombies > 0:
			// Zombies hold no resources and cannot act; the group has drained.
			return verdictGone, ""
		default:
			return verdictUnverified, scan.reason()
		}
	}
	if m.BootID == "" || cur == "" {
		return verdictUnverified, "boot id unavailable; group ownership cannot be verified"
	}
	if m.RunToken == "" {
		return verdictUnverified, "no run token recorded; group ownership cannot be verified"
	}
	leaderStart, err := strconv.ParseUint(m.AgentStart, 10, 64)
	if err != nil {
		return verdictUnverified, "recorded agent start time is not usable"
	}
	changed := scan.changed
	for _, mem := range scan.members {
		if mem.start < leaderStart {
			return verdictUnverified, fmt.Sprintf("pid %d in group started before the recorded agent", mem.pid)
		}
		env, err := src.readEnviron(mem.pid)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
			return verdictUnverified, fmt.Sprintf("read environment of pid %d: %v", mem.pid, err)
		}
		if err == nil && hasRunToken(env, m.RunToken) {
			continue
		}
		// No token: either the member exited after the scan (its environ is
		// gone or empty) or it is not ours. Only the first is acceptable, and
		// even then membership has changed under us.
		if !memberExited(src, mem, m.AgentPID) {
			return verdictUnverified, fmt.Sprintf("pid %d in group does not carry this launch's run token", mem.pid)
		}
		changed = true
	}
	if changed {
		// A vanished pid may have forked a member this scan never saw, so
		// disappearance alone proves nothing: only a fresh probe that finds
		// no group does.
		if probeGone(src, m.AgentPID) {
			return verdictGone, ""
		}
		return verdictChanging, "group membership changed during inspection and the group still exists"
	}
	return verdictOwned, ""
}

// memberExited reports whether mem has positively exited (record gone, dead,
// or replaced by a different process) since the scan.
func memberExited(src procSource, mem groupMember, pgid int) bool {
	raw, err := src.readStat(mem.pid)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
	}
	st, err := parseProcStat(raw)
	if err != nil {
		return false
	}
	if st.dead() {
		return true
	}
	// A different process now holds the pid; the member we saw is gone. Only
	// accept this when the newcomer is outside our group, so it cannot be an
	// unverified member.
	return st.start != mem.start && st.pgid != pgid
}

// hasRunToken reports whether the NUL-separated environment carries the
// exact run token entry.
func hasRunToken(environ []byte, token string) bool {
	want := []byte(runTokenEnv + "=" + token)
	for _, kv := range bytes.Split(environ, []byte{0}) {
		if len(kv) == len(want) && subtle.ConstantTimeCompare(kv, want) == 1 {
			return true
		}
	}
	return false
}
