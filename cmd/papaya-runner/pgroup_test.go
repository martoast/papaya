package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runner"
)

// rawStartTime returns field 22 of /proc/<pid>/stat even for a zombie, so a
// test can record the start time of a leader that exits immediately.
func rawStartTime(t *testing.T, pid int) string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	require.NoError(t, err)
	st, err := parseProcStat(raw)
	require.NoError(t, err)
	return strconv.FormatUint(st.start, 10)
}

// newStopStateDir makes a private state dir holding one thread directory and
// writes m as its meta.json.
func newStopStateDir(t *testing.T, thread string, m Meta) string {
	t.Helper()
	stateDir, err := os.MkdirTemp("/tmp", "pr-pgv-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	require.NoError(t, os.Chmod(stateDir, 0o700))
	dir := filepath.Join(stateDir, "threads", thread)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	m.Thread = thread
	require.NoError(t, writeMeta(dir, m))
	return stateDir
}

// countKills replaces killPGIDFn with a recorder that never signals anything.
func countKills(t *testing.T) *[]int {
	t.Helper()
	var calls []int
	orig := killPGIDFn
	killPGIDFn = func(pid int, sig syscall.Signal) error {
		calls = append(calls, pid)
		return nil
	}
	t.Cleanup(func() { killPGIDFn = orig })
	return &calls
}

func useProcSource(t *testing.T, src procSource) {
	t.Helper()
	orig := procFS
	procFS = src
	t.Cleanup(func() { procFS = orig })
}

// startForeignGroup starts a process group that is not ours: it carries no
// run token, standing in for an unrelated group at a reused numeric id.
func startForeignGroup(t *testing.T) int {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	cmd := exec.Command("/bin/sh", "-c", "sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// TestStopFallbackEarlierBootSendsNoSignal proves that metadata from an
// earlier boot never leads to a signal, even when a live group (here an
// unrelated one) sits at the recorded numeric id, and that the documented
// outcome is "stopped": nothing of a previous boot survives.
func TestStopFallbackEarlierBootSendsNoSignal(t *testing.T) {
	pgid := startForeignGroup(t)
	calls := countKills(t)
	stateDir := newStopStateDir(t, "t_reboot", Meta{
		Proc:       "p.1",
		AgentPID:   pgid,
		AgentStart: rawStartTime(t, pgid),
		BootID:     "00000000-0000-0000-0000-000000000000",
		RunToken:   "tok-reboot",
	})

	var out bytes.Buffer
	err := cmdStop(stateDir, []string{"--thread", "t_reboot", "--timeout", "250ms"}, &out)
	require.NoError(t, err)
	require.Contains(t, out.String(), `"stopped"`)
	require.Empty(t, *calls, "no signal may be sent on metadata from an earlier boot")
	require.NoError(t, syscall.Kill(-pgid, 0), "the unrelated group must be untouched")
}

// TestStopFallbackReusedLeaderPIDSendsNoSignal proves that an unrelated group
// at the stored numeric id, in the current boot and without this launch's
// run token, is never signalled and the stop is reported unconfirmed. The
// "same start" case is the worst one: pid, start time and boot id all match,
// and only the token tells the groups apart.
func TestStopFallbackReusedLeaderPIDSendsNoSignal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(actual uint64) uint64
	}{
		{"recorded_leader_started_earlier", func(a uint64) uint64 { return a - 1 }},
		{"same_start_time", func(a uint64) uint64 { return a }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pgid := startForeignGroup(t)
			actual, err := strconv.ParseUint(rawStartTime(t, pgid), 10, 64)
			require.NoError(t, err)
			calls := countKills(t)
			stateDir := newStopStateDir(t, "t_reuse", Meta{
				Proc:       "p.1",
				AgentPID:   pgid,
				AgentStart: strconv.FormatUint(tc.start(actual), 10),
				BootID:     currentBootID(),
				RunToken:   "tok-ours",
			})

			var out bytes.Buffer
			err = cmdStop(stateDir, []string{"--thread", "t_reuse", "--force", "--timeout", "250ms"}, &out)
			require.ErrorIs(t, err, errStopUnconfirmed)
			require.Contains(t, err.Error(), "run token")
			require.Empty(t, out.String())
			require.Empty(t, *calls, "an unverified group must not be signalled")
			require.NoError(t, syscall.Kill(-pgid, 0), "the unrelated group must be untouched")
		})
	}
}

const fakeBoot = "boot-a"

// fakeProcs is a scripted process table for the inconclusive-scan cases.
type fakeProcs struct {
	exists  bool
	probe   error
	listErr error
	stats   map[int]func() ([]byte, error)
	envs    map[int][]byte
	// probes, when non-empty, scripts successive existence probe results;
	// once drained, exists and probe answer.
	probes []error
	// onEnv runs before a member's environment is read, so a test can make
	// the process table change mid-inspection.
	onEnv func(pid int)
}

func (f *fakeProcs) source() procSource {
	return procSource{
		probeGroup: func(int) error {
			if len(f.probes) > 0 {
				err := f.probes[0]
				f.probes = f.probes[1:]
				return err
			}
			if !f.exists {
				return syscall.ESRCH
			}
			return f.probe
		},
		listPIDs: func() ([]int, error) {
			if f.listErr != nil {
				return nil, f.listErr
			}
			pids := make([]int, 0, len(f.stats))
			for pid := range f.stats {
				pids = append(pids, pid)
			}
			return pids, nil
		},
		readStat: func(pid int) ([]byte, error) {
			if fn, ok := f.stats[pid]; ok {
				return fn()
			}
			return nil, fs.ErrNotExist
		},
		readEnviron: func(pid int) ([]byte, error) {
			if f.onEnv != nil {
				f.onEnv(pid)
			}
			if env, ok := f.envs[pid]; ok {
				return env, nil
			}
			return nil, fs.ErrNotExist
		},
		bootID: func() string { return fakeBoot },
	}
}

func statLine(pid int, state string, pgid int, start uint64) func() ([]byte, error) {
	// Fields 3..22; the command name contains ") (" to exercise parsing.
	line := fmt.Sprintf("%d (a) (b) %s 1 %d %d 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0", pid, state, pgid, pgid, start)
	return func() ([]byte, error) { return []byte(line), nil }
}

// Pids far above any real pid, so the real-process checks in cmdStop see
// nothing there.
const fakeLeader = 4190001

func fakeMeta() Meta {
	return Meta{Proc: "p.1", AgentPID: fakeLeader, AgentStart: "100", BootID: fakeBoot, RunToken: "tok"}
}

func tokenEnv(tok string) []byte { return []byte("PATH=/bin\x00" + runTokenEnv + "=" + tok + "\x00") }

// TestStopFallbackInconclusiveScanIsUnconfirmed proves that when the kernel
// says the group exists but the process table cannot be fully read (denied
// records, malformed records, a platform without /proc), stop never emits a
// "stopped" frame and never signals.
func TestStopFallbackInconclusiveScanIsUnconfirmed(t *testing.T) {
	denied := func() ([]byte, error) { return nil, fs.ErrPermission }
	malformed := func() ([]byte, error) { return []byte("4190002 (x no close paren"), nil }
	for _, tc := range []struct {
		name string
		f    *fakeProcs
	}{
		{"denied_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			fakeLeader + 1: denied,
			fakeLeader + 2: statLine(fakeLeader+2, "Z", fakeLeader, 150),
		}}},
		{"denied_record_group_probe_eperm", &fakeProcs{exists: true, probe: syscall.EPERM, stats: map[int]func() ([]byte, error){
			fakeLeader + 1: denied,
		}}},
		{"malformed_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			fakeLeader + 1: malformed,
			fakeLeader + 3: statLine(fakeLeader+3, "S", 1, 50),
		}}},
		{"no_process_table", &fakeProcs{exists: true, listErr: errNoProcFS}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useProcSource(t, tc.f.source())
			calls := countKills(t)
			stateDir := newStopStateDir(t, "t_scan", fakeMeta())

			var out bytes.Buffer
			err := cmdStop(stateDir, []string{"--thread", "t_scan", "--timeout", "250ms"}, &out)
			require.ErrorIs(t, err, errStopUnconfirmed)
			require.Empty(t, out.String(), "incomplete evidence must not produce a stopped frame")
			require.Empty(t, *calls)
		})
	}
}

// TestStopFallbackVerifiedGroupIsSignalledOnce is the scripted positive path:
// a surviving member carrying the token, in the recorded boot and group,
// started after the leader, is signalled once; when it is gone the stop is
// confirmed.
func TestStopFallbackVerifiedGroupIsSignalledOnce(t *testing.T) {
	member := fakeLeader + 5
	f := &fakeProcs{
		exists: true,
		stats:  map[int]func() ([]byte, error){member: statLine(member, "S", fakeLeader, 120)},
		envs:   map[int][]byte{member: tokenEnv("tok")},
	}
	useProcSource(t, f.source())
	var sigs []syscall.Signal
	orig := killPGIDFn
	killPGIDFn = func(pid int, sig syscall.Signal) error {
		require.Equal(t, fakeLeader, pid)
		sigs = append(sigs, sig)
		f.exists = false // the group drains on the signal
		return nil
	}
	t.Cleanup(func() { killPGIDFn = orig })
	stateDir := newStopStateDir(t, "t_owned", fakeMeta())

	var out bytes.Buffer
	require.NoError(t, cmdStop(stateDir, []string{"--thread", "t_owned", "--timeout", "1s"}, &out))
	require.Contains(t, out.String(), `"stopped"`)
	require.Equal(t, []syscall.Signal{syscall.SIGTERM}, sigs)
}

// runFakeStop runs the stop fallback against f with signals recorded, not
// sent, and returns the output, the recorded signals and the error.
func runFakeStop(t *testing.T, f *fakeProcs) (string, []int, error) {
	t.Helper()
	useProcSource(t, f.source())
	calls := countKills(t)
	stateDir := newStopStateDir(t, "t_fake", fakeMeta())
	var out bytes.Buffer
	err := cmdStop(stateDir, []string{"--thread", "t_fake", "--force", "--timeout", "250ms"}, &out)
	return out.String(), *calls, err
}

// TestStopFallbackIncompleteScanWithVerifiedMemberSendsNoSignal is the
// reviewer's first case: one visible member carries this launch's token and
// is otherwise valid, but another record in the table could not be read or
// parsed. That record could be a live member that is not ours, so ownership
// of EVERY member is unproven: zero signals, no stopped frame, unconfirmed.
func TestStopFallbackIncompleteScanWithVerifiedMemberSendsNoSignal(t *testing.T) {
	member, other := fakeLeader+5, fakeLeader+6
	for _, tc := range []struct {
		name string
		rec  func() ([]byte, error)
	}{
		{"unreadable_record", func() ([]byte, error) { return nil, fs.ErrPermission }},
		{"malformed_record", func() ([]byte, error) { return []byte("4190006 (x no close paren"), nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeProcs{
				exists: true,
				stats:  map[int]func() ([]byte, error){member: statLine(member, "S", fakeLeader, 120), other: tc.rec},
				envs:   map[int][]byte{member: tokenEnv("tok")},
			}
			out, calls, err := runFakeStop(t, f)
			require.ErrorIs(t, err, errStopUnconfirmed)
			require.Empty(t, out, "an incomplete scan must not produce a stopped frame")
			require.Empty(t, calls, "an incomplete scan must not authorise a signal")
		})
	}
}

// TestStopFallbackDrainNeedsConclusiveEvidence is the reviewer's second
// case: "gone" is concluded only from ESRCH (before or after the listing) or
// from a complete zombie-only listing, never from an empty or changing view
// of a group the kernel still reports.
func TestStopFallbackDrainNeedsConclusiveEvidence(t *testing.T) {
	member := fakeLeader + 5
	t.Run("positive_probe_no_visible_member", func(t *testing.T) {
		f := &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			fakeLeader + 7: statLine(fakeLeader+7, "S", 1, 50),
		}}
		out, calls, err := runFakeStop(t, f)
		require.ErrorIs(t, err, errStopUnconfirmed)
		require.Empty(t, out)
		require.Empty(t, calls)
	})
	t.Run("last_member_vanishes_group_still_present", func(t *testing.T) {
		f := &fakeProcs{
			exists: true,
			stats:  map[int]func() ([]byte, error){member: statLine(member, "S", fakeLeader, 120)},
		}
		// The only observed member disappears while its environment is
		// read; the kernel keeps reporting the group.
		f.onEnv = func(pid int) { delete(f.stats, pid) }
		out, calls, err := runFakeStop(t, f)
		require.ErrorIs(t, err, errStopUnconfirmed)
		require.Empty(t, out)
		require.Empty(t, calls)
	})
	t.Run("complete_zombie_only_listing_is_stopped", func(t *testing.T) {
		// Zombies hold no resources and cannot act; with a complete listing
		// a positive probe over only zombies is a drained group.
		f := &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			member: statLine(member, "Z", fakeLeader, 120),
		}}
		out, calls, err := runFakeStop(t, f)
		require.NoError(t, err)
		require.Contains(t, out, `"stopped"`)
		require.Empty(t, calls)
	})
	t.Run("esrch_after_scan_is_stopped", func(t *testing.T) {
		// The group exists when probed and a live member is listed, but the
		// group has drained by the probe that follows the listing.
		f := &fakeProcs{
			probes: []error{nil, syscall.ESRCH},
			stats:  map[int]func() ([]byte, error){member: statLine(member, "S", fakeLeader, 120)},
			envs:   map[int][]byte{member: tokenEnv("tok")},
		}
		out, calls, err := runFakeStop(t, f)
		require.NoError(t, err)
		require.Contains(t, out, `"stopped"`)
		require.Empty(t, calls, "a group that is gone needs no signal")
	})
}

// TestDaemonDrainCheckNeedsConclusiveEvidence applies the same rule to the
// daemon's drain check (pgidAlive).
func TestDaemonDrainCheckNeedsConclusiveEvidence(t *testing.T) {
	m := fakeLeader + 5
	for _, tc := range []struct {
		name  string
		f     *fakeProcs
		alive bool
	}{
		{"no_group", &fakeProcs{}, false},
		{"positive_probe_empty_listing", &fakeProcs{exists: true}, true},
		{"vanished_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			m: func() ([]byte, error) { return nil, fs.ErrNotExist },
		}}, true},
		{"zombies_only", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			m: statLine(m, "Z", fakeLeader, 120),
		}}, false},
		{"live_member_then_esrch", &fakeProcs{probes: []error{nil, syscall.ESRCH}, stats: map[int]func() ([]byte, error){
			m: statLine(m, "S", fakeLeader, 120),
		}}, false},
		{"live_member_plus_denied_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			m:     statLine(m, "S", fakeLeader, 120),
			m + 1: func() ([]byte, error) { return nil, fs.ErrPermission },
		}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useProcSource(t, tc.f.source())
			require.Equal(t, tc.alive, pgidAlive(fakeLeader))
		})
	}
}

// TestScanAndVerifyGroupOutcomes pins each outcome of the scan and of the
// ownership check.
func TestScanAndVerifyGroupOutcomes(t *testing.T) {
	m := fakeMeta()
	a, b := fakeLeader+1, fakeLeader+2
	for _, tc := range []struct {
		name    string
		f       *fakeProcs
		scan    groupScanState
		verdict groupVerdict
	}{
		{"kernel_says_no_group", &fakeProcs{}, groupEmpty, verdictGone},
		{"only_zombies_all_read", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			a: statLine(a, "Z", fakeLeader, 120),
		}}, groupEmpty, verdictGone},
		// A record that vanished could have been a member that forked a
		// child the listing missed; with the group still present that is
		// not proof of drain.
		{"vanished_record_group_still_present", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			a: func() ([]byte, error) { return nil, fs.ErrNotExist },
		}}, groupUnknown, verdictChanging},
		{"positive_probe_no_visible_member", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			b: statLine(b, "S", 1, 50),
		}}, groupUnknown, verdictUnverified},
		{"positive_probe_empty_listing", &fakeProcs{exists: true}, groupUnknown, verdictUnverified},
		{"zombies_and_a_vanished_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			a: statLine(a, "Z", fakeLeader, 120),
			b: func() ([]byte, error) { return nil, fs.ErrNotExist },
		}}, groupUnknown, verdictChanging},
		{"valid_member_plus_denied_record", &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 100), b: func() ([]byte, error) { return nil, fs.ErrPermission }},
			envs:  map[int][]byte{a: tokenEnv("tok")},
		}, groupUnknown, verdictUnverified},
		{"denied_record", &fakeProcs{exists: true, stats: map[int]func() ([]byte, error){
			a: func() ([]byte, error) { return nil, fs.ErrPermission },
		}}, groupUnknown, verdictUnverified},
		{"every_member_carries_token", &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 100), b: statLine(b, "R", fakeLeader, 300)},
			envs:  map[int][]byte{a: tokenEnv("tok"), b: tokenEnv("tok")},
		}, groupAlive, verdictOwned},
		{"one_member_without_token", &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 100), b: statLine(b, "S", fakeLeader, 300)},
			envs:  map[int][]byte{a: tokenEnv("tok"), b: tokenEnv("other")},
		}, groupAlive, verdictUnverified},
		{"member_started_before_leader", &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 99)},
			envs:  map[int][]byte{a: tokenEnv("tok")},
		}, groupAlive, verdictUnverified},
		{"token_prefix_is_not_the_token", &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 100)},
			envs:  map[int][]byte{a: tokenEnv("tok-longer")},
		}, groupAlive, verdictUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.f.source()
			require.Equal(t, tc.scan, scanGroup(src, fakeLeader).state())
			v, _ := verifyAgentGroup(src, m)
			require.Equal(t, tc.verdict, v)
		})
	}

	t.Run("earlier_boot_short_circuits", func(t *testing.T) {
		old := m
		old.BootID = "boot-old"
		v, _ := verifyAgentGroup((&fakeProcs{exists: true}).source(), old)
		require.Equal(t, verdictEarlierBoot, v)
	})
	t.Run("missing_token_or_boot_in_meta_is_unverified", func(t *testing.T) {
		f := &fakeProcs{exists: true,
			stats: map[int]func() ([]byte, error){a: statLine(a, "S", fakeLeader, 100)},
			envs:  map[int][]byte{a: tokenEnv("tok")},
		}
		noTok := m
		noTok.RunToken = ""
		v, _ := verifyAgentGroup(f.source(), noTok)
		require.Equal(t, verdictUnverified, v)
		noBoot := m
		noBoot.BootID = ""
		v, _ = verifyAgentGroup(f.source(), noBoot)
		require.Equal(t, verdictUnverified, v)
	})
}

// TestDaemonPassesRunTokenToAgentAndMeta checks the launch side: the agent's
// environment carries the token recorded in meta.json, and meta.json is 0600.
func TestDaemonPassesRunTokenToAgentAndMeta(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec:            runner.Spec{Thread: "t_token", Agent: "fake", Argv: []string{"/bin/sh", "-c", "sleep 30"}, Cwd: dir},
			readyNotify:     func(m Meta) { ready <- m },
		})
	}()
	m := <-ready
	t.Cleanup(func() {
		_ = syscall.Kill(-m.AgentPID, syscall.SIGKILL)
		<-done
	})
	require.Len(t, m.RunToken, 32)
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", m.AgentPID))
	require.NoError(t, err)
	require.True(t, hasRunToken(env, m.RunToken))
	info, err := os.Stat(filepath.Join(dir, "meta.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	onDisk, err := readMeta(dir)
	require.NoError(t, err)
	require.Equal(t, m.RunToken, onDisk.RunToken)
}
