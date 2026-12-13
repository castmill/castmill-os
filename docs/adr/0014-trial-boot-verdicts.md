# ADR-0014: What a trial boot must prove

- Status: Proposed
- Date: 2026-12-10
- Resolves: REL-002 and UPD-003 as they hold today ([implementation status](../implementation-status.md)); [roadmap](../specs/11-roadmap.md), stage 1

## Context

After an update is activated, the new slot boots on trial. `castmill-health` (`agent/internal/health`) then has 10 minutes for every check to pass: the critical units, `/data`, the agent's state, a connected screen with recent frames on every connected output, and Castmill reached. Otherwise it marks the slot bad and reboots into the previous version, and the agent rejects that version on the device for good (`agent/internal/updater`, `Resume`).

That gets four things wrong for devices that update themselves at night, unattended, for years:

- **A good release is rolled back and banned when the site, not the release, is at fault.** If Castmill or the internet can't be reached during the trial while the link is up (an ISP outage, Castmill maintenance, DNS, a proxy, a captive portal), or no screen is connected (a TV switched off at the wall overnight), the trial fails. The ban then keeps the device on the old version, even though the release was fine.
- **A release that breaks the network is kept.** "No link" and "no default route" count as an outage outside the device, so a release that drops the Wi-Fi driver or the Ethernet firmware passes the backend check and is committed. The device can then never be updated again.
- **The deadline lives in the release under test.** If the new agent can't run the check at all, nothing rolls it back: GRUB counts reboots, not hangs.
- **The deadline counts from the health check's start,** which systemd restarts on failure, so a crashing check keeps extending it.

## Decision

Five rules. Each is one sentence an operator can follow from the device's report.

**1. An update is activated only when Castmill answered in the last 10 minutes.** Otherwise activation waits for a later moment in the maintenance window, or the next night. "Answered" means any HTTP response over a verified TLS connection, a server error included: the device reached Castmill, so its network path works. The check is made right before activating, also under "Update now": installing can take longer than 10 minutes or span a reboot.

**2. Just before activating, the running version records what the device has:** the network adapters of each kind (wired, Wi-Fi) and how many have a link, the graphics cards with screen connectors, and the connected screens. The new version is judged against that record (the baseline), not against an ideal device.

**3. The new version is rolled back when it shows a fault for 10 minutes in a row:**
- a critical service is down, `/data` is unusable or the agent isn't reporting (as today);
- a connected screen shows no frames (as today);
- fewer graphics cards with connectors than in the baseline;
- while Castmill isn't reached: fewer network adapters than in the baseline.

**4. When the only problem is that Castmill can't be reached, or that fewer screens are connected than in the baseline, the trial waits instead.** It commits as soon as every check passes. If it still can't decide at the start of the first maintenance window at least 12 hours after activation (24 hours after activation without a window, and 30 hours at most, so it always ends before the guard's 36), it ends: kept if Castmill was reached and only the screens were in doubt, rolled back otherwise. A release that broke only its own path to Castmill (TLS, the proxy, the firmware of the only link) is therefore back on the previous version after about 24 hours when it was activated in a daily window, at the start of the next one. After an "Update now" during the day, or with windows on some weekdays only, the 30-hour cap can come first, and the rollback then happens outside a window (for example at 22:00 after an "Update now" at 16:00 with the default 03:00 window).

**5. A rollback doesn't ban the version at once.** The version is tried again at the next maintenance window, also under "Update now", and banned on that device after its third failed trial. A release rejected by the boot-loop guard after it was committed (ADR-0011, decision 6) is banned at once, as today.

A guard outside the agent backs rules 3 and 4. `castmill-trial-guard.timer` runs a short shell script as root every 2 minutes. During a trial (the update state is "activating", or "installed" when power was cut between the activation and saving it, its target is the booted slot, and nothing committed it), it marks the slot bad and reboots when the health check hasn't reported in 5 minutes, or hasn't started 20 minutes after boot, or when the system has been up for 36 hours. It uses only `sh`, `grep`, `sed`, `/proc`, `rauc` and `systemctl`, and only uptime, never the wall clock, which Castmill can correct. The guard doesn't need `/data`: when `/data` isn't mounted 20 minutes after boot, it reboots whatever the update state, since the state, RAUC and the health check all live there. GRUB counts each of those boots and nothing marks them good, so after 3 attempts it boots the other slot (with a damaged `grubenv` GRUB counts nothing and boots slot A until the health check rewrites the file, [ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)); on the Pi any reset of a trial returns to the previous slot. A `/data` that is mounted but stalls is handled the same way: the guard reads the update state and the health report within half a minute, and when they don't come it reboots if the health check of this boot was deciding a trial and has gone silent (its heartbeat in `/run` is 5 minutes old), rejecting the slot first when a commit may have marked it good, and otherwise once `/data` hasn't answered for 20 minutes.

The guard is part of the release under trial, like everything on its slot: it is independent of the agent, not of the slot. It covers the case it is for, a new agent or health check that fails or hangs, with the slot's simplest tools. A slot broken below that (the kernel, systemd, the shell) doesn't get far enough to run either: a kernel panic reboots (`panic=10`), the hardware watchdog resets a hang where the PC has one, and GRUB's boot counting or the Pi's one-time tryboot then returns to the previous slot. A deadline that doesn't depend on the slot at all would have to live in the boot firmware or an initramfs, which this ADR doesn't add.

The 10 minutes of rule 3 count from when each check started failing in this boot, not from the health check's start: the failure times are kept in `/run` across restarts of the check, so a check that restarts can't postpone a rollback.

## Alternatives considered

- **A fuller design** (the design pass behind this ADR): the previous version re-runs the failed checks for 15 minutes and bans only if they pass there; failure times persisted across restarts of the check; a 60-minute rule for a lost link; strikes not counted when Castmill was reached; a one-time un-ban from Castmill. It handles a few more cases faster (a release that loses only Ethernet carrier rolls back in about an hour instead of the next night) and needs about twice the code, a Castmill change and more to explain. The small core was chosen; any of these can be added later without changing the rules above.
- **Probing a second internet host** to tell a broken TLS path from a site outage. One more moving part and another host every device contacts; rule 4's cap bounds the cost of not knowing.
- **A fixed cap** (12 hours): halves the worst case of rule 4, but the rollback reboot lands around midday, during opening hours.
- **Keeping "no link counts as an outage"**: the reason a release that breaks the network is committed today.

## Consequences

- A good release survives a night-time outage of Castmill, the internet or the screens. A release that breaks the network, the GPU or the player still rolls back, within 10 minutes when the evidence is on the device and by the next night when it isn't.
- A release that can't reach Castmill because of itself stays out of contact for up to about 24 hours when it was activated in a daily window, and up to 30 hours after an "Update now" during the day. With the cap, the end can fall outside a window.
- One spurious failure (a power cut during the trial, a reboot at the wrong moment) costs a retry, not the version. That includes a power cut that damages `grubenv` while the update is activated or committed: GRUB then boots slot A, which counts as a failed trial when the update was in B ([ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)).
- The first update from a release without this ADR: the trial runs the new release's health check and guard (they come with the slot being tried), but the previous release activated it, so there is no baseline and no trial length. The new check then keeps today's screen rule as a wait check, skips the hardware check and waits up to 24 hours. A rollback is recorded by the previous release's agent, which still rejects the version at once; the retries of rule 5 apply from the release after.
- Code: the baseline and the classes of checks in `agent/internal/health`, the activation rule and the retry count in `agent/internal/updater`, the probe's "answered" in `agent/internal/agent`, and `castmill-trial-guard` with its timer in `castmill-agent`. No new dependencies.
- Testing: unit tests for each rule and the scenarios below; in the VM: a trial with the network cut (waits, then commits when it returns), a release without the network adapter's driver (rolls back), and a health check that never starts (the guard rolls back).

| Scenario during the trial | Outcome |
|---|---|
| Castmill down or answering with errors | Waits; commits when it answers (an error answer counts) |
| ISP or DNS outage, proxy or captive portal | Waits; commits when Castmill answers; rolls back at the cap if it never does, retried later |
| TV switched off at the wall | Waits if fewer screens than before; commits at the cap if Castmill was reached |
| Release drops the Wi-Fi driver | Rolls back after 10 minutes |
| Release breaks Ethernet firmware (no carrier) | Waits; rolls back at the cap |
| Release breaks TLS to Castmill | Waits; rolls back at the cap |
| Release breaks the GPU driver | Rolls back after 10 minutes |
| Release's player crashes in a loop | Rolls back (frames, or the session's restart limit) |
| Release's agent can't run the check | The guard rolls back after 20 minutes |
| One power cut | x86: the trial goes on (one that damages `grubenv`: GRUB boots slot A: a failed trial when the update was in B; when it was in A, the trial goes on only if the new release reaches the health check, [ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)); Pi: back to the previous version, retried later |
| Cable unplugged before activation | Activation waits until Castmill answers |
| "Update now" during the day | Commits within minutes if everything passes |
