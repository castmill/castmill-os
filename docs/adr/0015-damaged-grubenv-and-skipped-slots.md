# ADR-0015: A damaged grubenv and a committed slot that doesn't start

- Status: Proposed
- Date: 2026-12-13
- Resolves: REL-001 and REL-005 as they hold today ([implementation status](../implementation-status.md)); [roadmap](../specs/11-roadmap.md), stage 1

## Context

On UEFI devices (x86-64, vm-arm64) the A/B state lives in `grubenv` on the ESP: `ORDER`, and per slot `X_OK` (bootable) and `X_TRY` (boot attempts since the last mark-good). GRUB reads it at every boot and writes it in place with `save_env` (`castmill-grub.cfg`). RAUC changes it through `grub-editenv`, which opens the file with truncation and writes it again, with no temporary file. The health check marks the booted slot good on every boot, so this happens on every boot, often while an installer plugs the screen in and out.

A power cut during that write leaves `grubenv` empty or cut short. Then:

- **GRUB boots its defaults:** slot A, with no boot counting (`save_env` refuses a damaged file). On a device whose committed version is in B, that is the older version.
- **RAUC can't read or mark any slot.** `grub-editenv` exits with "invalid environment block" for every read and write. RAUC calls both slots bad, the health check's mark-good fails and systemd runs it again every 30 seconds forever, the updater installs nothing (it waits while the booted slot is bad), and an installation would fail at RAUC's first step, marking the target slot bad.

Nothing on the device repaired it: the device stayed like that until someone went to it.

The second problem is how the agent read RAUC's "bad". RAUC calls a slot good only when it is in `ORDER` with `X_OK=1` and `X_TRY=0`. GRUB skips a committed slot X when X has used its 3 attempts (power cuts or a crash early in boot, before the health check resets the count) or when X's kernel can't be loaded, and boots the other slot. X then keeps `X_OK=1` and `X_TRY` at 1 to 3, so RAUC calls it bad. The updater (`Resume`) took "the committed slot is bad and the other one runs" for a rejection by the boot-loop guard (ADR-0011, decision 6) and banned the version on the device, with "rejected after it was committed (boot loop)". Three early power cuts, one kernel that didn't load once, or a damaged `grubenv` cost a working version for good. That is what ADR-0011 decision 4 set out to avoid when it kept GRUB from marking slots bad.

One more case: a trial slot whose 3 attempts GRUB used up keeps `X_OK=1`. The health check's cleanup after a fallback marks the failed slot bad, but it skipped slots that RAUC already calls bad, so that one was never marked.

## Decision

**1. The health check rewrites a damaged `grubenv`, and only a damaged one.** On a device whose ESP has `EFI/BOOT/grub.cfg` (not the Raspberry Pi, which boots with tryboot), `castmill-health` reads `grubenv` before it asks RAUC to mark any slot. It is damaged when:

- it is missing, or doesn't start with GRUB's signature line;
- a line has no `=` or no line end (GRUB stops reading there without an error);
- the `#` padding at the end doesn't follow a line end (`grub-editenv` and `save_env` then refuse to write it);
- `ORDER`, `A_OK`, `A_TRY`, `B_OK` or `B_TRY` is missing, or `ORDER` isn't "A B" or "B A", an `X_OK` isn't 0 or 1, an `X_TRY` isn't 0 to 3.

A `grubenv` that passes is never written by the agent: every other change stays with RAUC. The periodic report only reads it.

**2. The values come from the update state.** The booted slot reached the health check, so it is bootable, and this boot is its attempt 1. The other slot is bootable only if it holds a version that ran committed and wasn't rejected since: the last update once it is committed, or the version that ran when that update was installed (an installation always targets the slot that isn't booted).

| Case | `ORDER` | Booted slot | Other slot |
|---|---|---|---|
| A trial (or one committed in this trial) | booted first | `OK=1 TRY=1` | `OK=1` if it holds a committed version, `TRY=0` |
| The committed slot is the other one, and it holds that version | other first | `OK=1 TRY=1` | `OK=1 TRY=0` |
| Otherwise (the update state can't be read: the other slot gets `OK=0`) | booted first | `OK=1 TRY=1` | `OK=1` if it holds a committed version, `TRY=0` |

When GRUB's defaults booted the older version, the next reboot goes back to the committed one, with its 3 attempts and the booted slot to fall back to, unless the agent starts installing that version again first: while Castmill targets it, the agent installs it into that slot once the booted slot is marked good (decision 5), and it comes back through a trial. The mark-good that follows resets the booted slot's count and shows that RAUC can write the file again. A device that was never updated ends with the factory `grubenv`.

**3. It is written in place, like `save_env`.** The block is the one `grub-editenv create` and `set` make (the factory file's bytes), written over the existing file without truncating it first, then `fsync`, then read back. Over the usual 1024-byte file the same data sectors are rewritten and no FAT entry or file size changes; Linux still updates the file's time in its directory entry. FAT has no atomic rename. A write cut short is found by the next health check, which writes it again. Before writing, the health check holds updates and takes the verdict lock (as the boot-loop guard does), then reads RAUC's slots and the update state again. While RAUC is busy it writes nothing and fails, and systemd runs it again.

**4. Only the boot-loop guard's own record bans a committed version.** Right before the guard marks a looping slot bad, it writes `/data/castmill/state/loop-rejection.json` with the slot, its version and the boot ID. If it can't, it doesn't mark the slot. The updater bans a committed version only when its slot is marked bad and that record names it. Releases before this one write no record: their guard's count in `boot-loop.json` (5 short boots of that slot and version) counts as the record, as long as the next boot's health check hasn't counted another slot over it. This release marks its own counts (`records_rejections`), and they never count as one: its guard counts the fifth boot before it decides, and keeps the slot when the other one can't boot. The record goes when its slot is marked good again: the rejection didn't complete, or a new image there was committed.

**5. A committed slot that GRUB skipped is installed again, not re-armed.** The updater keeps the version and the state `running`, and sets `last_error` to "\<version\> (slot X) didn't start; running \<version\> (slot Y)". The notice goes when slot X boots again. While Castmill still targets that version, the agent installs it into X again once the health check has marked the running slot good. RAUC's mark-bad at the start of the installation clears X's old marks, and the version then goes through a normal trial. A truly broken slot is rewritten that way. A failure that persists fails the trial three times and is banned for that reason (ADR-0014, rule 5). The health check reports the skip in its local report as a failing `bootloader` check: "slot X used up its 3 boot attempts (…)" or "slot X's kernel couldn't be loaded". The check is added to the report after the checks a trial is judged by, so it never rolls a trial back.

**6. An activation waits while updates are held.** The updater's `mark-active` now checks the hold too, so the boot order can't switch to an update while the health check rejects a slot or rewrites `grubenv`. Undoing an activation doesn't wait: on a block `grub-editenv` can't read it writes nothing, and the rewrite puts the booted slot first, as the undo does. An installation admitted just before the hold can still reach RAUC during the rewrite, and RAUC's mark of its target slot can write back the damaged block. So after writing, the health check reads RAUC's state and the file once more, and runs again if RAUC got busy or the file changed.

**7. A normal boot of the update's slot records its installation.** Its health report carries the update state's attempt, as a trial's does. A version installed into the same slot again, after GRUB skipped it, is then a trial of its own: a report left from the earlier installation (when the check after the skip couldn't save one) doesn't commit it.

**8. After a fallback, a trial slot whose attempts GRUB used up is marked bad,** when `grubenv` still has `OK=1` for it. Otherwise GRUB's degraded boot, which takes the first slot in `ORDER` whatever its marks, could start the failed version again.

**Known gap, not addressed here.** With no slot left to try, GRUB's degraded boot takes the first slot in `ORDER` even when it is marked bad, and a damaged `grubenv` makes GRUB boot slot A whatever it holds. Either can boot a slot that was rolled back. That boot isn't a trial, so the health check marks it good and commits a rejected version. Closing it needs a "usable" check that reads `grubenv` and a reboot into the other slot; it is a separate change.

**Known gap: the repair needs the booted slot to reach the health check.** If `grubenv` is damaged while slot A is being activated (B committed, the update in A), GRUB boots A at every boot and counts nothing. A release that fails before the health check runs (a kernel panic, a watchdog reset, a health check that never starts) then boots A again and again: GRUB falls back only when a kernel can't be loaded, and `castmill-trial-guard`'s mark-bad fails on a damaged `grubenv`. Only a change to `grub.cfg` could close this, and `grub.cfg` reaches new installations only.

## Alternatives considered

- **Re-arming the skipped slot** (`mark-active` on it, no download). It brings the version back without a download, but the slot boots outside any trial, three failed boots after the last attempt. Installing it again costs a download and puts every return through a trial.
- **Writing a temporary file and renaming it**, as the agent does for its state on `/data`. On FAT a rename isn't atomic either, and it changes directory entries and allocation, which GRUB then has to follow. Writing the same sectors in place is what GRUB itself does, and a torn write is found and repeated.
- **Asking RAUC whether the device uses GRUB** (`system.conf`). `EFI/BOOT/grub.cfg` on the ESP says the same and is what GRUB reads.
- **A new field in `os_update:report`** for a skip or a repair. It needs a Castmill change; `last_error` and `current_version` already show it on the device page.
- **A way to unban versions** that earlier releases banned after a skip. Those look the same as real boot-loop rejections. Castmill offering a newer version gets such a device updated again; nothing is added.
- **Requiring the file to be exactly 1024 bytes.** GRUB doesn't, so a working file would be rewritten for nothing.

## Consequences

- A damaged `grubenv` no longer leaves a device that can't be updated, can't commit a slot, and runs the older version. The health check rewrites it in the boot where GRUB used its defaults; if that boot ran the older version, the next reboot returns to the committed one, or, while Castmill targets that version, it is installed again and comes back through a trial.
- A committed version is banned only when the boot-loop guard rejected it. Early power cuts, a kernel that failed to load, or a damaged `grubenv` keep the version, and the device says what it runs.
- After a skip with no target, a pinned target, a target of the running version, or no contact with Castmill, the device stays on the older version and says so in `last_error`. When the target is the skipped version, the installation replaces the notice with its own state.
- Versions that earlier releases banned after a skip stay banned on those devices. Castmill must offer a newer version.
- A power cut that damages `grubenv` while an update is activated or committed still costs one failed trial (ADR-0014, rule 5), not the version, when the update is in B. When it is in A, the trial goes on only if the new release reaches the health check (known gaps above).
- If RAUC doesn't answer when the agent starts after a rejection by a release before this one, the updater decides later, after the health check has replaced the count in `boot-loop.json`. It then takes the rejection for a skip and installs the version once more; the guard rejects it again.
- The Raspberry Pi is unaffected: it has no `grubenv`, and its tryboot backend calls a slot bad only after an explicit mark. Its boot-loop guard writes the record too, so its bans work as before.
- Code: `agent/internal/grubenv` (reading and writing the block, no new dependencies), `agent/internal/health/grub.go` (the repair and the skip check), the record in `bootloop.go`, the updater's `Resume` and activation.
- Testing: unit tests for the block format against the factory file, each row of the table above, the hold, a skip with 3 attempts used and with a kernel that didn't load, the record, the updater's skip and ban. In the x86-64 VM, on the 0.6.0 image with this health check run by hand: a `grubenv` of random bytes on a device never updated was rewritten and RAUC could mark slots again; an empty one with B committed was rewritten B first, and the next boot ran B; B with its 3 attempts used was reported and left as it was. Still to do: three real resets before the health check, a missing kernel in B, and GRUB's own `save_env` counting on a rewritten file.

| Scenario (B committed, A holds the previous version) | Before | Now |
|---|---|---|
| `grubenv` damaged by a power cut | GRUB boots A without counting; nothing is marked or installed again; the version is banned | The health check rewrites it (B first); the next reboot runs B, or, while vB is targeted, vB is installed again and comes back through a trial |
| `grubenv` missing | GRUB boots A; vB banned; the next boot's GRUB writes its defaults, with B not bootable | Same as damaged |
| Three power cuts early in B's boot | GRUB boots A; vB banned | A runs; `last_error` says so; vB installed again while targeted |
| B's kernel can't be loaded once | GRUB boots A; vB banned | Same as above |
| B reboots 5 times within 5 minutes after its boot | The guard rejects B; vB banned | Same, through the guard's record |
| Trial of B uses up its 3 attempts | Rolled back; B kept `B_OK=1` | Rolled back; B marked bad |
