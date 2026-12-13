# ADR-0011: dm-verity on the system slots

- Status: Accepted
- Date: 2026-11-29
- Resolves: SEC-001 ("integrity-verified (dm-verity) at runtime", [spec 01](../specs/01-vision-and-requirements.md)); [roadmap](../specs/11-roadmap.md), stage 2

## Context

The root filesystem is ext4, mounted read-only (SEC-001), but nothing checks its contents: a flipped bit on the SD card, a write from outside the OS or a modified image goes unnoticed. dm-verity checks every block against a hash tree when it is read, and fails the read when they don't match.

dm-verity needs the slot's **root hash**, and it must come from somewhere the slot itself can't change. Today:

- There is no initramfs. On UEFI (x86-64, vm-arm64), GRUB loads the kernel from the slot itself (`$SLOTROOT/boot/castmill-kernel`) with `root=PARTUUID=…`. On the Pi 5 the firmware loads it from the slot's boot partition (ADR-0009).
- RAUC writes the bundle's ext4 image to the inactive slot. GRUB's `grub.cfg` on the ESP is written once, by the image, and never updated; only `grubenv` changes (one 1 KiB block: GRUB rewrites it in place, RAUC's `grub-editenv` truncates it and writes it again, so a power cut can damage it; [ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)).
- On the Pi, `castmill-bootfs-install` (a RAUC post-install handler) writes the slot's boot partition, `cmdline.txt` included, from the new root filesystem.
- RAUC marks the target slot bad before writing it and runs the post-install handler afterwards (RAUC `src/install.c`). Both RAUC configurations set `activate-installed=false`, so the slot stays bad when the installation ends: `castmill-agent` activates it later (`mark-active other`, inside the maintenance window, UPD-003) and only then reboots into a trial boot. The agent's state is `installing` for the whole `rauc install`, handler included; after a power cut it starts the installation again (`installation interrupted`).
- Secure Boot, which would make the root hash trustworthy against someone with the disk in hand, comes in FC.

**Threat model until then.** dm-verity is **tamper-evident**: it catches corruption of the slot and changes made to the slot alone (for example by a process or a tool that can write the partition but not the ESP or the Pi's boot partitions). It doesn't stop an attacker who can also rewrite the ESP or a boot partition, where the root hash and the kernel live. This only holds if the kernel isn't on the slot: a kernel loaded from the slot runs before dm-verity exists, and a modified one could skip verification. Decision 4 moves the UEFI kernel to the ESP for that reason; on the Pi it is already on the boot partition.

## Decision

**1. The kernel sets up dm-verity; no initramfs.** The kernel's `dm-mod.create=` parameter (`CONFIG_DM_INIT`) creates the verity device before the root filesystem is mounted, and `dm-mod.waitfor=` waits for the disk. Both resolve devices with `early_lookup_bdev`, so they accept `PARTUUID=` (checked in Linux 6.18, `drivers/md/dm-init.c`, `dm-table.c`). The command line becomes:

```
dm-mod.waitfor=PARTUUID=<slot> root=/dev/dm-0
dm-mod.create="castmill-root,,,ro,0 <data sectors> verity 1 PARTUUID=<slot> PARTUUID=<slot> 4096 4096 <data blocks> <data blocks> sha256 <root hash> <salt> 1 restart_on_corruption"
```

**2. The slot holds the filesystem and its hash tree.** meta-oe's `image_types_verity` builds `castmill-os-image-<machine>.rootfs.ext4.verity`: the ext4 image with the hash tree appended (no superblock), and `.verity-params` with the root hash and sizes. That file is the slot image, in the disk image (`wic`, `--source rawcopy`) and in the bundle (`type=raw`; RAUC ≥ 1.15 takes the type from the manifest, not the file name). Castmill OS uses its own salt.

**3. The root hash travels in the signed bundle, and lives next to the bootloader.** The bundle manifest gets a `[meta.verity]` section (`RAUC_META_SECTIONS`) with the values of `.verity-params`, so they are covered by the bundle signature. RAUC passes them to post-install handlers (`RAUC_META_*`):

- **UEFI:** a new handler, `castmill-boot-install`, writes them into the slot's boot configuration on the ESP (decision 4).
- **Pi 5:** `castmill-bootfs-install` puts them in the slot's `cmdline.txt` on its boot partition.

The disk image gets the same files for slot A at build time.

**Boot files are copied only through verity.** Both handlers copy the kernel (and on the Pi the device trees, overlays and `config.txt`) from the slot RAUC has just written. Mounting that slot directly would let a slot-only writer swap the kernel between RAUC's write and the copy, and the swapped kernel, running before dm-verity exists, could skip verification. So each handler opens the new slot as a dm-verity device with the root hash and sizes from `RAUC_META_*` (covered by the bundle signature), mounts that read-only and copies from it. A block that doesn't match fails the read, the handler fails, and so does the installation. The device is set up by `castmill-agent verity open|close` (device-mapper ioctls), not `veritysetup`, so cryptsetup and its libraries stay out of the image.

**4. On UEFI, `grub.cfg` becomes a fixed dispatcher, and each slot's kernel and boot configuration live in files of their own on the ESP.** The shared `grub.cfg` is never replaced by an update: FAT has no atomic replace, and a torn `grub.cfg` would leave both slots unbootable (spec 05: losing power during installation must leave the old slot bootable).

- `grub.cfg` keeps today's slot selection and boot counting. Then, if `EFI/castmill/slot-<X>.cfg` exists, it sources it. That file loads the kernel from `EFI/castmill/kernel-<X>` with the verity parameters and sets `SLOT_CFG_OK=1` only if `linux` succeeded (`if linux …; then set SLOT_CFG_OK=1; fi`, as its last line). Without a `slot-<X>.cfg` it boots as today (decision 5).
- **Nothing leaves the device waiting in GRUB.** If `SLOT_CFG_OK` isn't set (a truncated file, a missing or invalid kernel) or `boot` returns (it only returns on failure), the attempt already counted against the slot stands, and `grub.cfg` boots the other slot in the same run when that slot is marked good, or when `grubenv` can't be read. Otherwise it restarts. GRUB never marks a slot bad itself (an earlier version of this decision did): the agent treats a committed slot marked bad as rejected for good, so one failed read would have cost a working version, and a fallback that depends on `save_env` fails when `grubenv` is damaged. *(Until [ADR-0015](0015-damaged-grubenv-and-skipped-slots.md) a working version was lost anyway: RAUC calls a slot whose attempts are counted bad, and the agent took that for a rejection. Now only the boot-loop guard's record rejects a committed version, and the health check rewrites a damaged `grubenv`.)* When no slot is marked good, or every good slot used its attempts, GRUB takes the first in `ORDER` and moves it to the end, so the slots alternate until one reaches the health check. A kernel that loads but fails later panics, and `panic=10` reboots it, so boot counting applies; `rootwait=60` makes a kernel that never finds its root partition panic too. *Implemented on UEFI ahead of the verity images; the handler must delete `slot-<X>.cfg` before RAUC writes slot X, so a half-written slot is never booted with an old kernel and root hash.*
- `castmill-boot-install` writes only the target slot's files (`kernel-<X>`, then `slot-<X>.cfg`, each under a temporary name, `fsync`, rename, `fsync` of the directory) and doesn't touch `grubenv`. The target slot is still marked bad while it runs (Context), so GRUB never selects it: a power cut at any point boots the old slot, and the agent installs the update again. The slot becomes bootable only when the agent activates it, after the handler has finished. The `SLOT_CFG_OK` check above covers damage found later, for example a corrupted ESP.
- Boot changes, like this one, reach devices through `slot-<X>.cfg` and the kernel, not through `grub.cfg`. Two kernels fit easily on the 256 MiB ESP (under 1 MiB is used today).

On the Pi the power-cut handling doesn't change: the handler already writes the target slot's boot partition, and the agent arms a trial (`set-primary`, a one-time tryboot) only after the installation, handler included, has finished. What changes is where `castmill-bootfs-install` reads from: the verified slot (above), not a direct mount of the partition.

**5. A slot without verity parameters boots as before.** If a slot has no `slot-<X>.cfg` (UEFI) or no `dm-mod.create` in its `cmdline.txt` (Pi), it boots with `root=PARTUUID=…` (on UEFI with the kernel from the slot, so without the protection described in the threat model). That is how devices move from 0.3 (see Consequences). Once no device needs it, a later release can refuse to boot without verity.

**6. Corruption reboots, and boot counting falls back.** `restart_on_corruption` reboots when a read fails verification. During a trial boot, GRUB's attempts or the Pi's tryboot then go back to the previous slot (REL-001). On UEFI the same holds for a committed slot when the corrupted blocks are read during boot: the health check marks the booted slot good on every boot (which resets GRUB's attempts), so a slot that reboots before that moves to the other slot after 3 boots. The agent doesn't reject its version for that: it reports it and installs the version again while Castmill targets it ([ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)).

A reboot after the health check, for example corruption in a file read later, resets GRUB's attempts every time, and the Pi firmware only falls back during a trial boot. So the health check also counts each slot's boots that end within 5 minutes (`agent/internal/health/bootloop.go`; the periodic report resets the count once the system has run that long). After 5 in a row it marks the slot bad and reboots into the other one, if that slot is good and holds a system (slot A always does; slot B once an update installed it). This works on both platforms, whatever the cause of the reboots. The agent's updater starts no installation from just before the health check decides until the reboot (a file under `/run`, checked under a lock), so it can't write the slot the device falls back to. The agent on the other slot then records the update as rolled back (its slot is marked bad, and the guard recorded the rejection in `/data` first: [ADR-0015](0015-damaged-grubenv-and-skipped-slots.md)) and never installs that version again. It never falls back to a slot that holds an update not committed yet. If marking the slot bad or the reboot fails, systemd runs the health check again and it retries; once the boot has run for 5 minutes the slot is kept and marked good again. The guard can't tell a reboot from a power cut, hence the strict thresholds: an installer plugging the screen in and out a few times doesn't roll it back, but a slot that reboots later than 5 minutes after boot isn't caught. It can't help on the Pi when a committed slot fails before the health check runs: the firmware keeps booting it. Closing that gap needs the firmware or an initramfs and is left for the Pi hardware tests; forward error correction (Alternatives) would make it rarer.

**7. ext4 stays; erofs is measured first.** erofs would make slots smaller (compression), but compressed blocks change more between versions, which works against adaptive updates (`block-hash-index`). v0.4 measures both (image size, update download size, boot time) before switching.

## Alternatives considered

- **An initramfs** (systemd-veritysetup or a script). It works on every bootloader and can verify a signature on the root hash. It also adds an image to build, update and keep in sync with the kernel, and boot time. dm-init does what's needed now. In FC, Secure Boot signs a UKI per slot whose embedded command line carries the root hash, so dm-init stays the mechanism.
- **The root hash inside the slot.** Not possible: the hash covers the file that would hold it.
- **Root hash signatures in the kernel** (`root_hash_sig_key_desc`). They need a key in the kernel keyring from userspace or a built-in key, so an initramfs, and they only help together with Secure Boot. FC.
- **Bundle hooks** (scripts inside the bundle) to write the verity files on devices still on 0.3. They would run on 0.3's RAUC configuration, before the Pi's post-install handler overwrites the boot partition, so they can't do the Pi part. Decision 5 is simpler.
- **Replacing `grub.cfg` in each update** (the first draft of this ADR). It is the only GRUB file both slots depend on, and a power cut while replacing it on FAT can leave neither slot bootable. A fixed dispatcher with per-slot files keeps every write on the target slot's side.
- **Forward error correction** (`VERITY_FEC`): repairs a few bad blocks instead of rebooting. It costs about 1.6% of the slot with 2 roots. Worth considering after the hardware tests, for SD cards.

## Consequences

- **Devices on 0.3:**
  - **UEFI:** 0.3's `grub.cfg` has no dispatcher and, per decision 4, updates never replace it. These devices keep booting without verity, with the kernel from the slot, until they are re-flashed with a 0.4 image. Before 1.0 only test devices run 0.3.
  - **Pi 5:** the first 0.4 update is installed by 0.3's handler, which copies `cmdline.txt` without verity, so that slot boots **without** verity (decision 5). The second update is installed by 0.4: the slot it activates has verity, while the fallback slot is still the first 0.4 installation, without it. The third update replaces that slot too; from then on both slots have verity.
  - Re-flashing with a 0.4 image gives verity on slot A right away. Slot B stays empty in the disk image (as today; writing it would double the image), so the first update fills it with verity, and from then on both slots have verity.
- **Slot size:** the hash tree is about 0.8% of the filesystem (sha256, 4 KiB blocks). The ext4 image plus the tree must fit `CASTMILL_SLOT_SIZE`; the build checks it.
- **Kernel:** `CONFIG_DM_INIT=y` (and `CONFIG_DM_VERITY=y`, already set).
- **Agent:** a `verity open|close` subcommand for the handlers (`agent/internal/verity`), and the boot-loop guard (decision 6). Reading the boot files through verity checks only the blocks they use, so it adds little to the installation.
- **Install time:** writing the kernel and configuration to the ESP adds about a second.
- **ESP:** about two kernels' worth of space, on a partition that is almost empty.
- **Nothing on the device writes the root filesystem** today; dm-verity makes any such attempt fail. `systemd-remount-fs`, `fsck` on the root and anything that expects a writable `/` must stay off. The QEMU tests (v1.0) boot both slots with verity.
- **Testing:**
  - In CI: `scripts/test-tryboot.sh`; `scripts/test-verity.sh` (build the verity image of a small ext4 file, read it through `castmill-agent verity open`, flip a byte, check that reading fails); and a new `scripts/test-boot-install.sh`, which runs `castmill-boot-install` on a FAT image, stops it after each step and checks that `grubenv` is untouched (the slot stays bad); and both handlers, run against a slot changed after it was written, must fail without writing boot files. GRUB's fallback (truncated `slot-<X>.cfg`, missing kernel, invalid kernel) runs in `grub-emu` where it can, otherwise in the VM.
  - In the VM: power off QEMU during `castmill-boot-install` and check that the old slot boots, the new one is never tried and the agent installs the update again; replace `kernel-<X>` with a truncated file and check that GRUB moves to the other slot by itself; then on the hardware.
