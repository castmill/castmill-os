// Command castmill-agent is the Castmill OS device agent. One binary, several
// roles (keeps the image small):
//
//	castmill-agent run         daemon (castmill-agent.service, user "agent")
//	castmill-agent health      post-boot health check, commits or rejects the slot
//	                           (castmill-health.service, root)
//	castmill-agent health --report-only   periodic check (castmill-health.timer)
//	castmill-agent provision   apply castmill.conf (castmill-provision.service, root)
//	castmill-agent identity    the device identity service (ADR-0016;
//	                           castmill-identity.service, root)
//	castmill-agent firewall-onlink
//	                           tell the firewall which networks the device is
//	                           attached to (castmill-firewall-onlink.service, root)
//	castmill-agent firewall-proxy
//	                           allow the proxy of castmill.conf in the firewall
//	                           (castmill-firewall-proxy.service, root)
//	castmill-agent proxy-env   write the checked proxy settings the agent, the
//	                           players and RAUC load (castmill-proxy-env.service, root)
//	castmill-agent provision-usb /dev/PARTITION
//	                           apply castmill.conf from a USB stick while offline
//	                           (castmill-usb-provision@.service, root, started by udev)
//	castmill-agent update URL VERSION [--now]
//	                           install an OS update bundle (development and support;
//	                           Castmill-driven OS updates come with the backend support)
//	castmill-agent session-config weston [LAYOUT]|players
//	                           compositor configuration for the display session, and
//	                           the players to run (castmill-outputs)
//	castmill-agent display OUTPUT on|off
//	                           switch a display over HDMI-CEC or DDC/CI (root; for
//	                           checking hardware: the device schedule does this itself)
//	castmill-agent display wall GRID OUTPUT... [--bezel H,V] | display wall clear
//	                           combine outputs into a video wall (ADR-0012; root)
//	castmill-agent verity open NAME DEVICE ROOT_HASH SALT DATA_BLOCKS | verity close NAME   (NAME: castmill-...)
//	                           read-only dm-verity device over a slot, for the RAUC
//	                           post-install handlers (ADR-0011; root); prints its node
//	castmill-agent status      print the agent state (for support / SSH on dev images)
//	castmill-agent version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/castmill/castmill-os/agent/internal/agent"
	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/display"
	"github.com/castmill/castmill-os/agent/internal/firewall"
	"github.com/castmill/castmill-os/agent/internal/health"
	"github.com/castmill/castmill-os/agent/internal/identity"
	"github.com/castmill/castmill-os/agent/internal/provision"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/session"
	"github.com/castmill/castmill-os/agent/internal/state"
	"github.com/castmill/castmill-os/agent/internal/system"
	"github.com/castmill/castmill-os/agent/internal/verity"
	"github.com/castmill/castmill-os/agent/internal/wifi"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath, "agent configuration file")
	verbose := fs.Bool("v", false, "debug logging")
	reportOnly := fs.Bool("report-only", false, "health: never mark slots or reboot")
	now := fs.Bool("now", false, "update: activate right after installing (ignore the maintenance window)")
	_ = fs.Parse(args)

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	// journald adds timestamps; keep lines short.
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && os.Getenv("JOURNAL_STREAM") != "" {
				return slog.Attr{}
			}
			return a
		}}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal(log, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "run":
		err = run(ctx, cfg, log)
	case "health":
		err = runHealth(ctx, cfg, log, *reportOnly)
	case "provision":
		err = runProvision(cfg, log)
	case "identity":
		err = runIdentity(ctx, cfg, log)
	case "firewall-proxy":
		err = firewallProxy(cfg)
	case "proxy-env":
		err = proxyEnv(cfg)
	case "firewall-onlink":
		err = firewallOnLink()
	case "provision-usb":
		err = runProvisionUSB(cfg, log, fs.Arg(0))
	case "status":
		err = printStatus(cfg)
	case "session-config":
		err = sessionConfig(cfg, fs.Arg(0), fs.Arg(1))
	case "update":
		err = requestUpdate(cfg, fs.Arg(0), fs.Arg(1), *now)
	case "display":
		if fs.Arg(0) == "wall" {
			err = setWall(cfg, fs.Args()[1:])
		} else {
			err = switchDisplay(fs.Arg(0), fs.Arg(1))
		}
	case "verity":
		err = verityCmd(fs.Args())
	case "version":
		fmt.Println(agent.Version)
	default:
		usage()
	}
	if err != nil {
		fatal(log, err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: castmill-agent run|health [--report-only]|provision|identity|update URL VERSION [--now]|display OUTPUT on|off|display wall GRID OUTPUT... [--bezel H,V]|display wall clear|session-config weston [LAYOUT]|players|verity open NAME DEVICE ROOT_HASH SALT DATA_BLOCKS|verity close NAME|status|version [--config FILE]")
	os.Exit(2)
}

func verityCmd(args []string) error {
	switch {
	case len(args) == 6 && args[0] == "open":
		blocks, err := strconv.ParseUint(args[5], 10, 64)
		if err != nil {
			return fmt.Errorf("data blocks: %w", err)
		}
		node, err := verity.Open(args[1], args[2], verity.Params{RootHash: args[3], Salt: args[4], DataBlocks: blocks})
		if err != nil {
			return err
		}
		fmt.Println(node)
		return nil
	case len(args) == 2 && args[0] == "close":
		return verity.Close(args[1])
	}
	usage()
	return nil
}

func fatal(log *slog.Logger, err error) {
	log.Error(err.Error())
	os.Exit(1)
}

func run(ctx context.Context, cfg *config.Agent, log *slog.Logger) error {
	a := &agent.Agent{Cfg: cfg, Log: log, ProxyEnvPath: provision.RunProxyEnv, RAUCProxyEnvPath: provision.RAUCProxyEnv}
	if r, err := rauc.Connect(); err != nil {
		log.Warn("RAUC not available; updates disabled", "err", err)
	} else {
		defer r.Close()
		a.RAUC = r
	}
	if m, err := system.NewManager(); err != nil {
		log.Warn("systemd D-Bus not available; unit control disabled", "err", err)
	} else {
		a.Systemd = m
	}
	if w, err := wifi.Connect(); err != nil {
		log.Warn("NetworkManager not available; no on-screen Wi-Fi setup", "err", err)
	} else {
		defer w.Close()
		a.WiFi = w
	}
	return a.Run(ctx)
}

// raucProbe asks RAUC for its status, for at most 30 s; late reports that it
// didn't answer in that time (it's there, unlike on a device without A/B).
func raucProbe(ctx context.Context, r rauc.Client) (late bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = r.Status(ctx)
	return err != nil && ctx.Err() != nil, err
}

func runHealth(ctx context.Context, cfg *config.Agent, log *slog.Logger, reportOnly bool) error {
	m, err := system.NewManager()
	if err != nil {
		return err
	}
	c := &health.Checker{Cfg: cfg, Systemd: m, Log: log, SysRoot: "/"}
	// GRUB devices only (ADR-0015); the periodic report only reads it.
	c.GrubenvPath = health.GrubenvPath(c.SysRoot)
	if !reportOnly {
		// RuntimeDirectory of castmill-health.service; read by
		// castmill-trial-guard (ADR-0014).
		c.HeartbeatPath = "/run/castmill-health/alive"
		c.FailingPath = "/run/castmill-health/failing.json"
		c.VerdictLockPath = "/run/castmill-health"
		c.MarkedGoodPath = "/run/castmill-health/marked-good"
		c.RejectedPath = "/run/castmill-health/rejected"
		c.CommittedPath = "/run/castmill-health/committed"
	}
	if reportOnly {
		// Before RAUC is asked anything (it may take its 30 s to not
		// answer): the boot has settled whatever it says.
		c.Settle()
	}
	if r, err := rauc.Connect(); err != nil {
		log.Warn("RAUC not available; health check is report-only", "err", err)
	} else if late, err := raucProbe(ctx, r); err != nil {
		r.Close()
		if late && !reportOnly {
			// Not a device without RAUC: systemd runs the check again.
			return fmt.Errorf("RAUC doesn't answer: %w", err)
		}
		log.Warn("RAUC has no slot status; health check is report-only", "err", err)
	} else {
		defer r.Close()
		c.RAUC = r
	}
	out, err := c.Run(ctx, reportOnly)
	if err != nil {
		return err
	}
	log.Info("health", "result", out.Report.Result, "trial", out.Report.Trial, "committed", out.Report.Committed,
		"slot", out.Report.Slot, "version", out.Report.Version)
	for _, ch := range out.Report.Checks {
		log.Info("check", "name", ch.Name, "ok", ch.OK, "detail", ch.Detail)
	}
	if out.NeedReboot {
		log.Error("rebooting into the previous slot")
		// Bounded, so an unanswered request ends in an error: systemd then
		// runs the health check again, which asks again.
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return m.Reboot(rctx)
	}
	return nil
}

func provisionPaths(cfg *config.Agent, sources []string) provision.Paths {
	uid, gid := -1, -1
	if u, err := user.Lookup("agent"); err == nil {
		uid, _ = strconv.Atoi(u.Uid)
		gid, _ = strconv.Atoi(u.Gid)
	}
	return provision.Paths{
		Sources:      sources,
		NMDir:        filepath.Join(cfg.ConfigDir(), "network"),
		ConfigDir:    cfg.ConfigDir(),
		TimesyncConf: filepath.Join(cfg.ConfigDir(), "timesyncd.conf"),
		ProxyEnv:     filepath.Join(cfg.ConfigDir(), "proxy.env"),
		Localtime:    cfg.LocaltimePath(),
		ZoneinfoDir:  "/usr/share/zoneinfo",
		AgentUID:     uid, AgentGID: gid,
		IdentityDir:   cfg.IdentityDir(),
		BootConf:      filepath.Join(cfg.Paths.BootDir, "castmill.conf"),
		CreatedMarker: "/run/castmill-data-setup/created",
	}
}

// identitySettings reads the live provisioning settings without treating an
// unreadable file as an absent opt-out.
func identitySettings(cfg *config.Agent, log *slog.Logger) (string, string) {
	prov := &config.Provisioning{}
	b, err := identity.ReadSmallFile(cfg.ProvisioningPath())
	if errors.Is(err, fs.ErrNotExist) {
		return "", config.BackendURL(cfg, prov)
	}
	if err == nil {
		err = json.Unmarshal(b, prov)
		if err == nil {
			var fields map[string]json.RawMessage
			err = json.Unmarshal(b, &fields)
			if err == nil {
				if fields == nil {
					err = errors.New("invalid provisioning object")
				}
				for key, value := range fields {
					if strings.EqualFold(key, "identity_pi_otp") && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
						err = errors.New("invalid identity_pi_otp")
						break
					}
				}
			}
		}
	}
	if err != nil {
		log.Warn("provisioning file unreadable", "err", err)
		return "off", config.BackendURL(cfg, nil)
	}
	return prov.IdentityPiOTP, config.BackendURL(cfg, prov)
}

// runIdentity is castmill-identity.service: it decides the device's
// identity root and answers the agent on identity.DefaultSocket. It runs in
// its own mount namespace (PrivateMounts=yes) and mounts efivarfs there:
// castmill-efivars-off.service removed it for everything else.
func runIdentity(ctx context.Context, cfg *config.Agent, log *slog.Logger) error {
	// pi_otp and the Castmill URL as provisioning.json has them now: a USB
	// stick can change them while the service runs. The agent owns the
	// file, so it is read with ReadSmallFile. An absent file defaults to
	// auto; an unreadable or malformed file leaves OTP off.
	settings := func() (string, string) {
		return identitySettings(cfg, log)
	}
	svc := identity.New(identity.Config{SysRoot: "/", DataDir: cfg.IdentityDir(), StateDir: cfg.StateDir(),
		Dev: cfg.Device.DevImage, Machine: cfg.Device.Machine, Settings: settings}, log)
	svc.MountEFI()
	svc.Init(ctx)
	allow := []int{0}
	if u, err := user.Lookup("agent"); err == nil {
		uid, _ := strconv.Atoi(u.Uid)
		allow = append(allow, uid)
	} else {
		log.Warn("user agent", "err", err)
	}
	gid := -1
	if g, err := user.LookupGroup("castmill-id"); err == nil {
		gid, _ = strconv.Atoi(g.Gid)
	} else {
		log.Warn("group castmill-id; only root can use the socket", "err", err)
	}
	ln, err := identity.Listen(identity.DefaultSocket, gid)
	if err != nil {
		return err
	}
	_ = system.Notify("READY=1")
	return (&identity.Server{Svc: svc, Log: log, Allow: allow}).Serve(ctx, ln)
}

func runProvision(cfg *config.Agent, log *slog.Logger) error {
	p := provisionPaths(cfg, provision.DefaultSources(cfg.Paths.BootDir))
	uid, gid := p.AgentUID, p.AgentGID
	if err := recordHardware(cfg); err != nil {
		log.Warn("hardware info", "err", err)
	}
	if _, err := os.Lstat(p.Localtime); os.IsNotExist(err) {
		if err := provision.SetTimezone(p.ZoneinfoDir, p.Localtime, "UTC"); err != nil {
			log.Warn("default timezone", "err", err)
		}
		_ = os.Lchown(p.Localtime, uid, gid)
	}
	res, err := provision.Apply(p, cfg.Backend.AllowOverride, log)
	// Every boot, before NetworkManager: castmill.conf or the time zone
	// (which Castmill can change) may have changed it.
	if cc := provision.ApplyWiFiCountry(p, wifiCountryConf(cfg), log); cc != "" {
		log.Info("Wi-Fi country", "country", cc)
	}
	if err != nil {
		return err
	}
	if res == nil {
		log.Info("no castmill.conf found")
		return nil
	}
	log.Info("provisioning applied", "source", res.Source, "applied", strings.Join(res.Applied, ","))
	return nil
}

// firewallOnLink tells the firewall which networks the device is directly
// attached to, so that it treats them as the local network whatever their
// addresses are (castmill.nft, sets onlink4 and onlink6). Run by
// castmill-firewall-onlink.service: when NetworkManager reports a change,
// and every minute.
func firewallOnLink() error {
	// Both tables or nothing: with half the routes the sets would lose
	// networks, and what they hold now stays until the next run.
	var routes [2]string
	for i, family := range []string{"-4", "-6"} {
		out, err := exec.Command("ip", family, "route", "show").Output()
		if err != nil {
			return fmt.Errorf("ip %s route show: %w", family, err)
		}
		routes[i] = string(out)
	}
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(firewall.OnLinkRules(routes[0], routes[1]))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// firewallProxy lets the device reach the proxy of castmill.conf, which the
// firewall otherwise refuses when it is on the local network or on another
// port than the web's (castmill.nft, chain output_proxy). Run by
// castmill-firewall-proxy.service: at boot and whenever the proxy settings
// change, in the device's own network namespace (provisioning from a USB
// stick runs without a network).
func firewallProxy(cfg *config.Agent) error {
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(provision.ProxyFirewallRules(provisionPaths(cfg, nil).ProxyEnv))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// proxyEnv writes the environment file of the agent, the players and RAUC
// from the proxy settings castmill.conf left on data, keeping only checked
// proxy variables (provision.SafeProxyEnv). Without settings the file is
// empty. Run as root by castmill-proxy-env.service: at boot after
// provisioning, and whenever the settings change.
func proxyEnv(cfg *config.Agent) error {
	p := provisionPaths(cfg, nil)
	b, err := os.ReadFile(p.ProxyEnv)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	env := provision.SafeProxyEnv(string(b), filepath.Join(p.ConfigDir, "proxy-ca.pem"))
	return config.WriteFileAtomic(provision.RunProxyEnv, []byte(env), 0o644)
}

// wifiCountryConf: the cfg80211 option, linked from
// /etc/modprobe.d/castmill-wifi-country.conf (castmill-base).
func wifiCountryConf(cfg *config.Agent) string {
	return filepath.Join(cfg.ConfigDir(), "wifi-country.conf")
}

// recordHardware stores serial and model where the unprivileged agent can
// read them (DMI serials are root-only).
func recordHardware(cfg *config.Agent) error {
	read := func(paths ...string) string {
		for _, p := range paths {
			if b, err := os.ReadFile(p); err == nil {
				if s := strings.TrimSpace(strings.TrimRight(string(b), "\x00")); s != "" &&
					!strings.EqualFold(s, "To be filled by O.E.M.") && !strings.EqualFold(s, "Default string") {
					return s
				}
			}
		}
		return ""
	}
	hw := map[string]string{
		"serial": read("/sys/class/dmi/id/product_serial", "/sys/firmware/devicetree/base/serial-number", "/sys/class/dmi/id/product_uuid"),
		"model":  read("/sys/firmware/devicetree/base/model", "/sys/class/dmi/id/product_name"),
	}
	return config.WriteJSONAtomic(filepath.Join(cfg.ConfigDir(), "hardware.json"), hw, 0o644)
}

func printStatus(cfg *config.Agent) error {
	out := map[string]any{}
	if rt, err := state.LoadRuntime(cfg.RuntimeStatePath()); err == nil {
		out["agent"] = rt
	} else {
		out["agent"] = "not running (" + err.Error() + ")"
	}
	out["update"] = state.LoadUpdate(filepath.Join(cfg.StateDir(), "update.json"))
	if d := session.LoadDisplay(cfg.DisplayConfigPath()); len(d.Walls) > 0 {
		l := session.Active("/", cfg.DisplayConfigPath())
		walls := []map[string]any{}
		for _, w := range l.Walls {
			walls = append(walls, map[string]any{"grid": w.Grid, "outputs": w.Outputs,
				"size": fmt.Sprintf("%dx%d", w.Area.W, w.Area.H)})
		}
		out["walls"] = map[string]any{"in_use": walls, "errors": l.Errors}
	}
	var id identity.Info
	if err := (&identity.Client{}).Call(context.Background(), "info", nil, &id); err == nil {
		out["identity"] = id
	} else {
		out["identity"] = "identity service: " + err.Error()
	}
	var rep any
	if config.ReadJSON(cfg.HealthReportPath(), &rep) == nil {
		out["health"] = rep
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// sessionConfig prints the compositor configuration or the players to run
// (run by the session script as the player user, and by castmill-outputs).
// "weston LAYOUT" also records the layout in the file LAYOUT, which the
// players, health checks and schedules follow while the session runs.
func sessionConfig(cfg *config.Agent, what, layoutPath string) error {
	switch what {
	case "weston":
		connectors := session.Connectors("/")
		d := session.LoadDisplay(cfg.DisplayConfigPath())
		l := session.Plan("/", connectors, d)
		for _, e := range l.Errors {
			fmt.Fprintln(os.Stderr, "castmill-agent:", e)
		}
		if layoutPath != "" {
			if err := session.SaveLayout(layoutPath, l); err != nil {
				return err
			}
		}
		fmt.Print(session.WestonINI(connectors, d, l))
	case "players":
		for _, p := range session.Active("/", cfg.DisplayConfigPath()).Players() {
			fmt.Println(strings.Join(p, " "))
		}
	default:
		return fmt.Errorf("session-config: unknown format %q (weston, players)", what)
	}
	return nil
}

// setWall stores a video wall in display.json and restarts the display
// session: "2x2 HDMI-A-1 HDMI-A-2 HDMI-A-3 HDMI-A-4 [--bezel 40,40]", or
// "clear". Modes not set yet are fixed to the displays' current preferred
// modes, so the layout doesn't depend on which displays are connected when
// the session starts.
func setWall(cfg *config.Agent, args []string) error {
	const use = "usage: castmill-agent display wall GRID OUTPUT... [--bezel H,V] | display wall clear"
	path := cfg.DisplayConfigPath()
	d := session.LoadDisplay(path)
	switch {
	case len(args) == 1 && args[0] == "clear":
		d.Walls = nil
	case len(args) >= 3:
		w := api.Wall{Grid: args[0]}
		for i := 1; i < len(args); i++ {
			if args[i] == "--bezel" || args[i] == "-bezel" {
				if i+1 >= len(args) {
					return errors.New(use)
				}
				i++
				if _, err := fmt.Sscanf(args[i], "%d,%d", &w.Bezel[0], &w.Bezel[1]); err != nil {
					return fmt.Errorf("--bezel H,V: %w", err)
				}
				continue
			}
			w.Outputs = append(w.Outputs, args[i])
		}
		session.FixModes("/", &d, w)
		// One wall per output: drop older walls using any of these outputs.
		var keep []api.Wall
		for _, old := range d.Walls {
			if !overlaps(old.Outputs, w.Outputs) {
				keep = append(keep, old)
			}
		}
		d.Walls = append(keep, w)
		l := session.Plan("/", session.Connectors("/"), d)
		mine := fmt.Sprintf("wall %d (", len(d.Walls))
		for _, e := range l.Errors {
			if strings.HasPrefix(e, mine) {
				return errors.New(e)
			}
		}
	default:
		return errors.New(use)
	}
	if err := session.SaveDisplay(path, d); err != nil {
		return err
	}
	fmt.Println("saved; restarting the display session")
	// A deliberate restart: don't let it count towards the start limits
	// that reboot the device or restart the session on crash loops.
	_ = exec.Command("systemctl", "reset-failed", "castmill-session.service", "castmill-player@*.service").Run()
	return exec.Command("systemctl", "restart", "castmill-session.service").Run()
}

func overlaps(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// requestUpdate records the desired OS version; the running agent installs
// it in the background and activates it in the maintenance window (or right
// away with --now).
func requestUpdate(cfg *config.Agent, url, version string, now bool) error {
	if url == "" || version == "" {
		return fmt.Errorf("usage: castmill-agent update URL VERSION [--now]")
	}
	d := api.Desired{Version: version, BundleURL: url, ActivatePolicy: api.ActivateWindow}
	if now {
		d.ActivatePolicy = api.ActivateNow
	}
	if err := config.WriteJSONAtomic(agent.DesiredPath(cfg), d, 0o644); err != nil {
		return err
	}
	fmt.Printf("requested update to %s (%s); follow it with: castmill-agent status\n", version, d.ActivatePolicy)
	return nil
}

func switchDisplay(output, power string) error {
	if output == "" || (power != "on" && power != "off") {
		return fmt.Errorf("usage: castmill-agent display OUTPUT on|off")
	}
	c := &display.Controller{SysRoot: "/", DevRoot: "/dev"}
	method, err := c.SetPower(output, power == "on")
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s (%s)\n", output, power, method)
	return nil
}
