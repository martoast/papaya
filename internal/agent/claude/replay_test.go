package claude

import (
	"bufio"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

var update = flag.Bool("update", false, "rewrite the golden files")

type recorded struct {
	Dir  string          `json:"dir"`
	Line json.RawMessage `json:"line"`
}

// load reads a recording as runner lines: sequence = line number, time = a
// fixed clock, so output is the same on every run.
func load(t *testing.T, path string) []runner.Line {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []runner.Line
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	var seq int64
	for sc.Scan() {
		var r recorded
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		seq++
		var src runner.LineSource
		switch r.Dir {
		case "in":
			src = runner.SrcHub
		case "out":
			src = runner.SrcAgent
		default:
			t.Fatalf("%s line %d: unknown direction %q", path, seq, r.Dir)
		}
		if len(r.Line) == 0 {
			t.Fatalf("%s line %d: no line", path, seq)
		}
		out = append(out, runner.Line{Seq: seq, Time: 1_700_000_000_000 + seq*10, Src: src, Line: r.Line})
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("%s: %v", path, err) // a truncated or oversized recording must not pass as a short one
	}
	return out
}

type nopWriter struct{}

func (nopWriter) Write(string, json.RawMessage, []string) error { return nil }

// summary is what a replay leaves behind: the final version of every item and
// request in timeline order, and the other updates in the order they came.
type summary struct {
	Items    []agent.Item    `json:"items"`
	Requests []agent.Request `json:"requests"`
	Trace    []string        `json:"trace"`
}

func replay(t *testing.T, lines []runner.Line) summary {
	t.Helper()
	s := newSession(agent.Thread{ID: "t_test"}, nopWriter{})
	items, reqs := map[string]agent.Item{}, map[string]agent.Request{}
	var sum summary
	apply := func(ups []agent.Update) {
		for _, u := range ups {
			switch {
			case u.Item != nil:
				items[u.Item.ID] = *u.Item
			case u.Request != nil:
				reqs[u.Request.NativeID] = *u.Request
				sum.Trace = append(sum.Trace, "request "+u.Request.Kind+" "+u.Request.Status)
			case u.RequestCancelled != "":
				sum.Trace = append(sum.Trace, "request cancelled "+u.RequestCancelled)
			case u.Control != nil:
				sum.Trace = append(sum.Trace, "control "+u.Control.Subtype+" ok="+boolStr(u.Control.OK))
			case u.Run != nil:
				sum.Trace = append(sum.Trace, "run "+string(u.Run.Status))
			case u.Steer != nil:
				sum.Trace = append(sum.Trace, "steer "+u.Steer.State)
			case u.Stream != nil:
				// counted, not listed: how text is cut into frames is not the contract
			case u.TurnEnd != nil:
				sum.Trace = append(sum.Trace, "turn end "+string(u.TurnEnd.Status)+" idle="+boolStr(s.IdleOK()))
			case u.Thread != nil:
				d := u.Thread
				switch {
				case d.Phase != nil:
					sum.Trace = append(sum.Trace, "phase "+*d.Phase)
				case d.Model != nil && d.NativeSessionID == nil:
					sum.Trace = append(sum.Trace, "model "+*d.Model)
				case d.PermMode != nil && d.NativeSessionID == nil:
					sum.Trace = append(sum.Trace, "mode "+*d.PermMode)
				case d.NativeSessionID != nil:
					sum.Trace = append(sum.Trace, "init")
				}
			}
		}
	}
	for _, l := range lines {
		ups, err := s.Apply(l)
		if err != nil {
			t.Fatalf("seq %d: %v", l.Seq, err)
		}
		apply(ups)
		apply(s.Flush(l.Time))
	}
	for _, it := range items {
		sum.Items = append(sum.Items, it)
	}
	for _, r := range reqs {
		sum.Requests = append(sum.Requests, r)
	}
	sortItems(sum.Items)
	sortReqs(sum.Requests)
	return sum
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func sortItems(a []agent.Item) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && (a[j-1].Pos > a[j].Pos || (a[j-1].Pos == a[j].Pos && a[j-1].ID > a[j].ID)); j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

func sortReqs(a []agent.Request) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1].CreatedAt > a[j].CreatedAt; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

// TestReplayGolden replays every recorded session and compares the result with
// its golden file. Run with -update after an intended change and read the diff.
func TestReplayGolden(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ndjson")
	if len(files) == 0 {
		t.Fatal("no recordings")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".ndjson")
		t.Run(name, func(t *testing.T) {
			got, err := json.MarshalIndent(replay(t, load(t, f)), "", " ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			golden := filepath.Join("testdata", name+".golden.json")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("no golden file: run with -update (%v)", err)
			}
			if string(want) != string(got) {
				t.Errorf("replay of %s differs from %s; run with -update and review the diff", f, golden)
			}
		})
	}
}

// TestReplayTwice: applying the same log to two sessions gives identical
// output, and no item is left running after a turn ends.
func TestReplayDeterministicAndSettled(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ndjson")
	for _, f := range files {
		lines := load(t, f)
		a, _ := json.Marshal(replay(t, lines))
		b, _ := json.Marshal(replay(t, lines))
		if string(a) != string(b) {
			t.Errorf("%s: two replays differ", f)
		}
		sum := replay(t, lines)
		ended := false
		for _, tr := range sum.Trace {
			if strings.HasPrefix(tr, "turn end") {
				ended = true
			}
		}
		if !ended {
			continue
		}
		for _, it := range sum.Items {
			if it.Status == agent.ItemRunning || it.Status == agent.ItemWaiting || it.Status == agent.ItemPending {
				t.Errorf("%s: item %s (%s) left %s after the turn ended", f, it.ID, it.Type, it.Status)
			}
		}
		for _, r := range sum.Requests {
			if r.Status == agent.ReqPending {
				t.Errorf("%s: request %s left pending", f, r.ID)
			}
		}
	}
}
