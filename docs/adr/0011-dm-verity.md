# ADR-0011: dm-verity on the system slots

- Status: Proposed
- Date: 2026-11-29
- Resolves: SEC-001 ("integrity-verified (dm-verity) at runtime", [spec 01](../specs/01-vision-and-requirements.md)); roadmap v0.4

## Context

The root filesystem is ext4, mounted read-only (SEC-001), but nothing checks its contents: a flipped bit on the SD card, a write from outside the OS or a modified image goes unnoticed. dm-verity checks every block against a hash tree when it is read, and fails the read when they don't match.

dm-verity needs the slot's **root hash**, and it must come from somewhere the slot itself can't change. Today:

- There is no initramfs. GRUB (x86-64, vm-arm64) or the Pi firmware (ADR-0009) boots the kernel from the slot with `root=PARTUUID=…`.
- RAUC writes the bundle's ext4 image to the inactive slot. GRUB's `grub.cfg` on the ESP is written once, by the image, and never updated.
- On the Pi, `castmill-bootfs-install` (a RAUC post-install handler) writes the slot's boot partition, `cmdline.txt` included, from the new root filesystem.
- Secure Boot, which would make the root hash trustworthy against someone with the disk in hand, comes in FC. Until then dm-verity is **tamper-evident**: it catches corruption and changes to the slot, not an attacker who can also rewrite the boot partition.

## Decision

**1. The kernel sets up dm-verity; no initramfs.** The kernel's `dm-mod.create=` parameter (`CONFIG_DM_INIT`) creates the verity device before the root filesystem is mounted, and `dm-mod.waitfor=` waits for the disk. Both resolve devices with `early_lookup_bdev`, so they accept `PARTUUID=` (checked in Linux 6.18, `drivers/md/dm-init.c`, `dm-table.c`). The command line becomes:

```
dm-mod.waitfor=PARTUUID=<slot> root=/dev/dm-0
dm-mod.create="castmill-root,,,ro,0 <data sectors> verity 1 PARTUUID=<slot> PARTUUID=<slot> 4096 4096 <data blocks> <data blocks> sha256 <root hash> <salt> 1 restart_on_corruption"
```

**2. The slot holds the filesystem and its hash tree.** meta-oe's `image_types_verity` builds `castmill-os-image-<machine>.rootfs.ext4.verity`: the ext4 image with the hash tree appended (no superblock), and `.verity-params` with the root hash and sizes. That file is the slot image, in the disk image (`wic`, `--source rawcopy`) and in the bundle (`type=raw`; RAUC ≥ 1.15 takes the type from the manifest, not the file name). Castmill OS uses its own salt.

**3. The root hash travels in the signed bundle, and lives next to the bootloader.** The bundle manifest gets a `[meta.verity]` section (`RAUC_META_SECTIONS`) with the values of `.verity-params`, so they are covered by the bundle signature. RAUC passes them to post-install handlers (`RAUC_META_*`):

- **UEFI:** a new handler, `castmill-boot-install`, writes `EFI/BOOT/verity-<A|B>.env` (a GRUB environment file) on the ESP. `grub.cfg` loads the file of the slot it boots and adds the parameters above.
- **Pi 5:** `castmill-bootfs-install` puts them in the slot's `cmdline.txt` on its boot partition.

The disk image gets the same files for slot A at build time.

**4. Each slot brings its boot configuration.** On UEFI, `castmill-boot-install` also replaces `grub.cfg` on the ESP with the new slot's copy (written to a temporary file, then renamed), as the Pi handler already does for its boot files. Boot changes, like this one, then reach devices through updates. Every `grub.cfg` must still boot the other slot, with or without verity.

**5. A slot without verity parameters boots as before.** If a slot has no `verity-<slot>.env` (UEFI) or no `dm-mod.create` in its `cmdline.txt` (Pi), it boots with `root=PARTUUID=…`. That is how devices move from 0.3 (see Consequences). Once no device needs it, a later release can refuse to boot without verity.

**6. Corruption reboots, and boot counting falls back.** `restart_on_corruption` reboots when a read fails verification. During a trial boot, GRUB's attempts or the Pi's tryboot then go back to the previous slot (REL-001). On UEFI the same holds for a committed slot when the corrupted blocks are read during boot: the health check marks the booted slot good on every boot (which resets GRUB's attempts), so a slot that reboots before that moves to the other slot after 3 boots. Corruption in a file read only later (a reboot loop after the health check) isn't caught this way; the agent could count verity reboots (`dm-verity` logs them) and mark the slot bad. The Pi firmware only falls back during a trial boot, so a committed, corrupted slot would keep rebooting. Closing that gap (for example a boot counter in the Pi's boot partition) is left for the Pi hardware tests.

**7. ext4 stays; erofs is measured first.** erofs would make slots smaller (compression), but compressed blocks change more between versions, which works against adaptive updates (`block-hash-index`). v0.4 measures both (image size, update download size, boot time) before switching.

## Alternatives considered

- **An initramfs** (systemd-veritysetup or a script). It works on every bootloader and can verify a signature on the root hash. It also adds an image to build, update and keep in sync with the kernel, and boot time. dm-init does what's needed now. In FC, Secure Boot signs a UKI per slot whose embedded command line carries the root hash, so dm-init stays the mechanism.
- **The root hash inside the slot.** Not possible: the hash covers the file that would hold it.
- **Root hash signatures in the kernel** (`root_hash_sig_key_desc`). They need a key in the kernel keyring from userspace or a built-in key, so an initramfs, and they only help together with Secure Boot. FC.
- **Bundle hooks** (scripts inside the bundle) to write the verity files on devices still on 0.3. They would run on 0.3's RAUC configuration, before the Pi's post-install handler overwrites the boot partition, so they can't do the Pi part. Decision 5 is simpler.
- **Forward error correction** (`VERITY_FEC`): repairs a few bad blocks instead of rebooting. It costs about 1.6% of the slot with 2 roots. Worth considering after the hardware tests, for SD cards.

## Consequences

- **Devices on 0.3** install the first 0.4 update with their own RAUC configuration: no `castmill-boot-install` handler, and the Pi handler copies `cmdline.txt` without verity. That update boots **without** verity (decision 5). The next update is installed by 0.4, and from then on every slot has verity. Re-flashing with a 0.4 image gives verity right away.
- **Slot size:** the hash tree is about 0.8% of the filesystem (sha256, 4 KiB blocks). The ext4 image plus the tree must fit `CASTMILL_SLOT_SIZE`; the build checks it.
- **Kernel:** `CONFIG_DM_INIT=y` (and `CONFIG_DM_VERITY=y`, already set).
- **Install time:** writing the ESP files adds well under a second.
- **Nothing on the device writes the root filesystem** today; dm-verity makes any such attempt fail. `systemd-remount-fs`, `fsck` on the root and anything that expects a writable `/` must stay off. The QEMU tests (v1.0) boot both slots with verity.
- **Testing:** `scripts/test-tryboot.sh` and a new `scripts/test-verity.sh` (build the verity image of a small ext4 file, flip a byte, check that reading fails) run in CI; the boot itself is checked in the VM, then on the hardware.
