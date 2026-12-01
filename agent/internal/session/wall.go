package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
)

// Video walls (ADR-0012): the player of a wall's first output gets a window
// the size of the wall, and Weston's kiosk-shell (patched) shows each output
// its part of it.

const (
	// MaxWallSide limits a wall's width and height in pixels: both Chromium
	// and Weston's GL renderer keep the whole window in one texture.
	MaxWallSide = 8192
	// independentStride separates outputs that aren't part of a wall when
	// walls are placed, so they never overlap whatever their mode.
	independentStride = 8192
	maxBezel          = 2000
)

var (
	validGrid = regexp.MustCompile(`^([1-4])x([1-4])$`)
	modeSize  = regexp.MustCompile(`^(\d{2,5})x(\d{2,5})(?:@(\d{2,3}(?:\.\d+)?))?$`)
)

// Display is display.json: per-output settings and video walls.
type Display struct {
	Outputs map[string]api.OutputConfig `json:"outputs,omitempty"`
	Walls   []api.Wall                  `json:"walls,omitempty"`
}

// LoadDisplay reads display.json. It also accepts the older format, a plain
// map of outputs. A missing or unreadable file is an empty configuration.
func LoadDisplay(path string) Display {
	var d Display
	if b, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(b, &d) != nil || (d.Outputs == nil && d.Walls == nil) {
			d = Display{}
			_ = json.Unmarshal(b, &d.Outputs)
		}
	}
	if d.Outputs == nil {
		d.Outputs = map[string]api.OutputConfig{}
	}
	return d
}

// SaveDisplay writes display.json.
func SaveDisplay(path string, d Display) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return config.WriteJSONAtomic(path, d, 0o644)
}

// Rect is an area of the compositor's global space.
type Rect struct{ X, Y, W, H int }

// PlacedWall is a valid wall with its geometry.
type PlacedWall struct {
	api.Wall
	Cols, Rows int
	CellW      int // one screen, after rotation
	CellH      int
	Area       Rect
}

// Layout is what the session runs: the walls in use, why others were
// ignored, which player shows each output and where outputs are placed.
type Layout struct {
	Walls  []PlacedWall
	Errors []string
	// Owner maps an output to the output whose player shows it (itself
	// unless it is part of a wall). Disabled outputs have no owner.
	Owner map[string]string
	// Position of every output; empty when there are no walls (Weston
	// places outputs left to right, as before).
	Position map[string][2]int
}

// Plan validates the walls and lays out the outputs. sysRoot is "/" on a
// device; it is used to read the preferred modes of connected outputs.
func Plan(sysRoot string, connectors []string, d Display) Layout {
	l := Layout{Owner: map[string]string{}, Position: map[string][2]int{}}
	known := map[string]bool{}
	for _, c := range connectors {
		known[c] = true
	}
	used := map[string]bool{}
	x := 0
	for i, w := range d.Walls {
		pw, err := placeWall(sysRoot, known, used, d.Outputs, w)
		if err != nil {
			l.Errors = append(l.Errors, fmt.Sprintf("wall %d (%s %s) not used: %v",
				i+1, w.Grid, strings.Join(w.Outputs, ","), err))
			continue
		}
		pw.Area.X = x
		x += pw.Area.W
		for k, o := range pw.Outputs {
			used[o] = true
			l.Owner[o] = pw.Outputs[0]
			col, row := k%pw.Cols, k/pw.Cols
			l.Position[o] = [2]int{pw.Area.X + col*(pw.CellW+pw.Bezel[0]), row * (pw.CellH + pw.Bezel[1])}
		}
		l.Walls = append(l.Walls, pw)
	}
	for _, c := range connectors {
		if used[c] {
			continue
		}
		if !d.Outputs[c].Disabled {
			l.Owner[c] = c
		}
		if len(l.Walls) > 0 {
			l.Position[c] = [2]int{x, 0}
			x += independentStride
		}
	}
	if len(l.Walls) == 0 {
		l.Position = map[string][2]int{}
	}
	return l
}

func placeWall(sysRoot string, known, used map[string]bool, outs map[string]api.OutputConfig, w api.Wall) (PlacedWall, error) {
	pw := PlacedWall{Wall: w}
	m := validGrid.FindStringSubmatch(w.Grid)
	if m == nil {
		return pw, fmt.Errorf("grid must be COLUMNSxROWS, 1 to 4 each, e.g. 2x2")
	}
	pw.Cols, pw.Rows = int(m[1][0]-'0'), int(m[2][0]-'0')
	n := pw.Cols * pw.Rows
	if n < 2 {
		return pw, fmt.Errorf("a wall needs at least 2 outputs")
	}
	if len(w.Outputs) != n {
		return pw, fmt.Errorf("a %s grid needs %d outputs, got %d", w.Grid, n, len(w.Outputs))
	}
	for _, b := range w.Bezel {
		if b < 0 || b > maxBezel {
			return pw, fmt.Errorf("bezel gaps must be 0 to %d pixels", maxBezel)
		}
	}
	seen := map[string]bool{}
	var transform, refresh string
	for k, o := range w.Outputs {
		switch {
		case !validName.MatchString(o) || !known[o]:
			return pw, fmt.Errorf("no output %q on this device", o)
		case seen[o] || used[o]:
			return pw, fmt.Errorf("output %s is used twice", o)
		case outs[o].Disabled:
			return pw, fmt.Errorf("output %s is disabled", o)
		case outs[o].Scale > 1:
			return pw, fmt.Errorf("output %s is scaled; walls need scale 1", o)
		}
		seen[o] = true
		tr := outs[o].Transform
		if !transforms[tr] || tr == "" {
			tr = "normal"
		}
		if k > 0 && tr != transform {
			return pw, fmt.Errorf("outputs have different rotations (%s, %s)", transform, tr)
		}
		transform = tr
		cw, ch, hz, ok := outputSize(sysRoot, o, outs[o].Mode)
		if hz != "" {
			if refresh != "" && hz != refresh {
				return pw, fmt.Errorf("outputs have different refresh rates (%s, %s Hz)", refresh, hz)
			}
			refresh = hz
		}
		if !ok {
			continue // not connected and no mode set: takes the others' size
		}
		if strings.HasSuffix(tr, "90") || strings.HasSuffix(tr, "270") {
			cw, ch = ch, cw
		}
		if pw.CellW != 0 && (cw != pw.CellW || ch != pw.CellH) {
			return pw, fmt.Errorf("outputs have different resolutions (%dx%d, %dx%d)", pw.CellW, pw.CellH, cw, ch)
		}
		pw.CellW, pw.CellH = cw, ch
	}
	if pw.CellW == 0 {
		return pw, fmt.Errorf("resolution unknown: no output connected and no mode set")
	}
	pw.Area.W = pw.Cols*pw.CellW + (pw.Cols-1)*w.Bezel[0]
	pw.Area.H = pw.Rows*pw.CellH + (pw.Rows-1)*w.Bezel[1]
	if pw.Area.W > MaxWallSide || pw.Area.H > MaxWallSide {
		return pw, fmt.Errorf("%dx%d is larger than %d pixels per side", pw.Area.W, pw.Area.H, MaxWallSide)
	}
	return pw, nil
}

// outputSize is the resolution an output will use: its configured mode, or
// the preferred mode its display reports (the first line of the connector's
// "modes"). hz is the refresh rate when the configured mode sets one.
func outputSize(sysRoot, output, mode string) (w, h int, hz string, ok bool) {
	if m := modeSize.FindStringSubmatch(mode); m != nil {
		fmt.Sscan(m[1], &w)
		fmt.Sscan(m[2], &h)
		return w, h, m[3], true
	}
	paths, _ := filepath.Glob(filepath.Join(sysRoot, "sys/class/drm", "card*-"+output, "modes"))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		first, _, _ := strings.Cut(string(b), "\n")
		if m := modeSize.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
			fmt.Sscan(m[1], &w)
			fmt.Sscan(m[2], &h)
			return w, h, "", true
		}
	}
	return 0, 0, "", false
}

// PreferredMode is the preferred mode of a connected output ("1920x1080"),
// or "" if unknown.
func PreferredMode(sysRoot, output string) string {
	if w, h, _, ok := outputSize(sysRoot, output, ""); ok {
		return fmt.Sprintf("%dx%d", w, h)
	}
	return ""
}

// Players lists the players to run: for each, the output it is named after,
// then the other outputs of its wall. A player runs while any of them is
// connected.
func (l Layout) Players() [][]string {
	byPlayer := map[string][]string{}
	for o, p := range l.Owner {
		if o != p {
			byPlayer[p] = append(byPlayer[p], o)
		} else if _, ok := byPlayer[p]; !ok {
			byPlayer[p] = nil
		}
	}
	var out [][]string
	for p, rest := range byPlayer {
		sort.Strings(rest)
		out = append(out, append([]string{p}, rest...))
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// PlayerConnected reports, for each player, whether any of its outputs is
// connected.
func (l Layout) PlayerConnected(connected map[string]bool) map[string]bool {
	out := map[string]bool{}
	for o, p := range l.Owner {
		out[p] = out[p] || connected[o]
	}
	return out
}

// Outputs returns the outputs a player shows.
func (l Layout) Outputs(player string) []string {
	for _, p := range l.Players() {
		if p[0] == player {
			return p
		}
	}
	return []string{player}
}
