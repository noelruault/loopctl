package loop

import (
	"reflect"
	"testing"
	"time"
)

func TestDriverPID(t *testing.T) {
	tests := []struct {
		name    string
		matched []int
		ppid    map[int]int
		wantPID int
		wantOK  bool
	}{
		{
			name:    "no matches",
			matched: nil,
			wantOK:  false,
		},
		{
			// 100 (parent not matched) is the top of the tree; 200's parent 100 IS matched.
			name:    "parent outside matched set wins",
			matched: []int{100, 200},
			ppid:    map[int]int{100: 1, 200: 100},
			wantPID: 100,
			wantOK:  true,
		},
		{
			// Every match has a matched parent -> fall back to lowest pid.
			name:    "cyclic-ish all-matched-parents falls back to lowest",
			matched: []int{300, 400},
			ppid:    map[int]int{300: 400, 400: 300},
			wantPID: 300,
			wantOK:  true,
		},
		{
			name:    "single pid returns itself",
			matched: []int{42},
			ppid:    map[int]int{42: 1},
			wantPID: 42,
			wantOK:  true,
		},
		{
			// Unsorted input: the driver (top-of-tree 500) is found regardless of order.
			name:    "unsorted input, deep tree",
			matched: []int{700, 500, 600},
			ppid:    map[int]int{500: 1, 600: 500, 700: 600},
			wantPID: 500,
			wantOK:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tbl := procTable{ppid: tt.ppid}
			pid, ok := driverPID(tt.matched, tbl)
			if ok != tt.wantOK || (ok && pid != tt.wantPID) {
				t.Errorf("driverPID(%v) = (%d, %v), want (%d, %v)",
					tt.matched, pid, ok, tt.wantPID, tt.wantOK)
			}
		})
	}
}

func TestTreePIDs(t *testing.T) {
	// 100 -> {200, 300}; 200 -> {400}. Pre-order, children ascending.
	children := map[int][]int{
		100: {300, 200}, // deliberately unsorted; treePIDs sorts
		200: {400},
	}
	got := treePIDs(100, children)
	want := []int{100, 200, 400, 300}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("treePIDs = %v, want %v", got, want)
	}
}

func TestIsPaused(t *testing.T) {
	children := map[int][]int{100: {200}, 200: {300}}
	tests := []struct {
		name  string
		state map[int]string
		want  bool
	}{
		{"none stopped", map[int]string{100: "S", 200: "R", 300: "S"}, false},
		{"deep child stopped", map[int]string{100: "S", 200: "S", 300: "T"}, true},
		{"root stopped with plus suffix", map[int]string{100: "T+", 200: "S", 300: "S"}, true},
		{"empty states", map[int]string{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tbl := procTable{state: tt.state}
			if got := isPaused(100, children, tbl); got != tt.want {
				t.Errorf("isPaused = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseEtime(t *testing.T) {
	tests := []struct {
		in     string
		want   time.Duration
		wantOK bool
	}{
		{"05:09", 5*time.Minute + 9*time.Second, true},
		{" 01:02:03", 1*time.Hour + 2*time.Minute + 3*time.Second, true},
		{"1-01:02:03", 25*time.Hour + 2*time.Minute + 3*time.Second, true},
		{"", 0, false},
		{"garbage", 0, false},
		{"1:2:3:4", 0, false},
		{"x-01:02:03", 0, false},
	}
	for _, tt := range tests {
		got, ok := parseEtime(tt.in)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("parseEtime(%q) = (%v, %v), want (%v, %v)", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestFrozenChild(t *testing.T) {
	children := map[int][]int{100: {200}}
	tests := []struct {
		name       string
		state      map[int]string
		etime      map[int]time.Duration
		wantOK     bool
		wantResult time.Duration
	}{
		{
			name:  "root stopped alone -> cleanly paused, nothing to strand",
			state: map[int]string{100: "T", 200: "S"},
			etime: map[int]time.Duration{100: time.Hour},
		},
		{
			name:       "descendant stopped -> stranded for its own age",
			state:      map[int]string{100: "T", 200: "T"},
			etime:      map[int]time.Duration{100: 3 * time.Hour, 200: 5 * time.Minute},
			wantOK:     true,
			wantResult: 5 * time.Minute,
		},
		{
			name:   "descendant stopped but etime unreadable -> unknown, not frozen",
			state:  map[int]string{100: "T", 200: "T"},
			etime:  map[int]time.Duration{100: time.Hour},
			wantOK: false,
		},
		{
			name:  "nothing stopped",
			state: map[int]string{100: "S", 200: "R"},
			etime: map[int]time.Duration{200: time.Minute},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tbl := procTable{state: tt.state}
			got, ok := frozenChild(100, children, tbl, tt.etime)
			if ok != tt.wantOK || (ok && got != tt.wantResult) {
				t.Errorf("frozenChild = (%v, %v), want (%v, %v)", got, ok, tt.wantResult, tt.wantOK)
			}
		})
	}
}

func TestParsePgrepOutput(t *testing.T) {
	tests := []struct {
		in   string
		want []int
	}{
		{"", nil},
		{"\n\n", nil},
		{"123\n456\n", []int{123, 456}},
		{"  789  \n", []int{789}},
		{"12\ngarbage\n34", []int{12, 34}},
	}
	for _, tt := range tests {
		if got := parsePgrepOutput(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("parsePgrepOutput(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestChildrenOf(t *testing.T) {
	ppid := map[int]int{200: 100, 300: 100, 400: 200}
	got := childrenOf(ppid)
	if len(got[100]) != 2 || len(got[200]) != 1 {
		t.Errorf("childrenOf = %v", got)
	}
}

// fakeProber is a synthetic process tree for testing probeState end to end without touching the OS.
type fakeProber struct {
	matched  []int
	ppid     map[int]int
	state    map[int]string
	children map[int][]int
	cmds     map[int]string        // pid -> argv line (lane detection); empty = serial runner
	etime    map[int]time.Duration // pid -> ps etime; a missing key reads as ok=false
}

func (f fakeProber) matchPIDs(string) []int { return f.matched }
func (f fakeProber) ppidOf(pid int) (int, bool) {
	p, ok := f.ppid[pid]
	return p, ok
}
func (f fakeProber) stateOf(pid int) string  { return f.state[pid] }
func (f fakeProber) childPIDs(pid int) []int { return f.children[pid] }

// cmds maps a pid to its argv line; a pid with no entry reads as the serial runner.
func (f fakeProber) cmdOf(pid int) string { return f.cmds[pid] }

func (f fakeProber) etimeOf(pid int) (time.Duration, bool) {
	d, ok := f.etime[pid]
	return d, ok
}

func TestProbeState(t *testing.T) {
	tests := []struct {
		name        string
		pr          fakeProber
		wantPID     int
		wantRunning bool
		wantPaused  bool
	}{
		{
			name:        "nothing matched -> stopped",
			pr:          fakeProber{},
			wantRunning: false,
		},
		{
			name: "running not paused",
			pr: fakeProber{
				matched:  []int{100, 200},
				ppid:     map[int]int{100: 1, 200: 100},
				state:    map[int]string{100: "S", 200: "R"},
				children: map[int][]int{100: {200}},
			},
			wantPID:     100,
			wantRunning: true,
			wantPaused:  false,
		},
		{
			name: "running and paused (child stopped)",
			pr: fakeProber{
				matched:  []int{100},
				ppid:     map[int]int{100: 1},
				state:    map[int]string{100: "S", 200: "T"},
				children: map[int][]int{100: {200}},
			},
			wantPID:     100,
			wantRunning: true,
			wantPaused:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pid, running, paused := probeState(tt.pr, "pat")
			if running != tt.wantRunning || paused != tt.wantPaused || (running && pid != tt.wantPID) {
				t.Errorf("probeState = (pid=%d running=%v paused=%v), want (pid=%d running=%v paused=%v)",
					pid, running, paused, tt.wantPID, tt.wantRunning, tt.wantPaused)
			}
		})
	}
}
