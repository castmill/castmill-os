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

// LayoutFile is where the display session records the layout Weston
// loaded, relative to the system root.
const LayoutFile = "run/castmill-session/layout.json"

// SaveLayout records the layout the display session starts with.
func SaveLayout(path string, l Layout) error {
	return config.WriteJSONAtomic(path, l, 0o644)
}

// Active is the layout of the running display session: the one Weston
// loaded, so players, health checks and schedules match what the screens
// show even if modes changed since. Outputs that appeared later are
// independent. Without a session it is planned from display.json.
func Active(sysRoot, displayPath string) Layout {
	d := LoadDisplay(displayPath)
	connectors := Connectors(sysRoot)
	var l Layout
	if config.ReadJSON(filepath.Join(sysRoot, LayoutFile), &l) != nil || l.Owner == nil {
		return Plan(sysRoot, connectors, d)
	}
	for _, c := range connectors {
		if _, ok := l.Owner[c]; !ok && !d.Outputs[c].Disabled && !l.inWall(c) {
			l.Owner[c] = c
		}
	}
	return l
}

func (l Layout) inWall(output string) bool {
	for _, w := range l.Walls {
		for _, o := range w.Outputs {
			if o == output {
				return true
			}
		}
	}
	return false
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
	refreshSet := false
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
		case outs[o].Mode == "current":
			return pw, fmt.Errorf("output %s uses mode current; walls need a set mode", o)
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
		// Every set mode needs the same refresh rate, given or not: Weston
		// picks the rate of a mode without one itself.
		if modeSize.MatchString(outs[o].Mode) {
			if refreshSet && hz != refresh {
				return pw, fmt.Errorf("outputs have different refresh rates (%s, %s)", rate(refresh), rate(hz))
			}
			refresh, refreshSet = hz, true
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

func rate(hz string) string {
	if hz == "" {
		return "not set"
	}
	return hz + " Hz"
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

// FixModes sets the mode of a wall's outputs that have none: the mode each
// connected display prefers now, and the same mode for displays that aren't
// connected. The wall's size then doesn't depend on which displays are on
// when the session starts.
func FixModes(sysRoot string, d *Display, w api.Wall) {
	unset := func(m string) bool { return m == "" || m == "preferred" || m == "current" }
	common := ""
	for _, o := range w.Outputs {
		oc := d.Outputs[o]
		if unset(oc.Mode) {
			if mode := PreferredMode(sysRoot, o); mode != "" {
				oc.Mode = mode
				d.Outputs[o] = oc
			}
		}
		if common == "" && !unset(oc.Mode) {
			common = oc.Mode
		}
	}
	for _, o := range w.Outputs {
		if oc := d.Outputs[o]; unset(oc.Mode) && common != "" {
			oc.Mode = common
			d.Outputs[o] = oc
		}
	}
}

// PreferredMode is the preferred mode of a connected output with its
// refresh rate when the EDID gives it ("1920x1080@60"), or "" if unknown.
func PreferredMode(sysRoot, output string) string {
	w, h, _, ok := outputSize(sysRoot, output, "")
	if !ok {
		return ""
	}
	if hz := preferredRefresh(sysRoot, output, w, h); hz > 0 {
		return fmt.Sprintf("%dx%d@%d", w, h, hz)
	}
	return fmt.Sprintf("%dx%d", w, h)
}

// preferredRefresh is the refresh rate of the display's preferred timing,
// the first detailed timing of its EDID, rounded as the kernel rounds it
// (drm_mode_vrefresh), if that timing is w×h and not interlaced. 0 if
// unknown.
func preferredRefresh(sysRoot, output string, w, h int) int {
	paths, _ := filepath.Glob(filepath.Join(sysRoot, "sys/class/drm", "card*-"+output, "edid"))
	for _, p := range paths {
		e, err := os.ReadFile(p)
		if err != nil || len(e) < 128 || e[0] != 0 || e[1] != 0xff {
			continue
		}
		t := e[54:72]
		clock := int(t[0]) | int(t[1])<<8 // 10 kHz
		hActive, hBlank := int(t[2])|int(t[4]&0xf0)<<4, int(t[3])|int(t[4]&0x0f)<<8
		vActive, vBlank := int(t[5])|int(t[7]&0xf0)<<4, int(t[6])|int(t[7]&0x0f)<<8
		total := (hActive + hBlank) * (vActive + vBlank)
		if clock == 0 || total == 0 || t[17]&0x80 != 0 || hActive != w || vActive != h {
			continue
		}
		return (clock*10000 + total/2) / total
	}
	return 0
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
