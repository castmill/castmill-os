# ADR-0016: Persistent device identity

- Status: Proposed (steps 1 and 2 implemented in PR #45)
- Date: 2026-12-15
- Changes: [ADR-0013](0013-video-walls-from-castmill.md) (how a PC's host and its outputs are identified and checked), `docs/operate/factory-reset.md` (reclaim and resale)
- Depends on: Castmill's device-key login (Castmill `agents/systems/DEVICE-KEYS.md`, proposed in castmill/castmill#741 on branch `docs/device-keys` until it merges), which defines the signed message, the algorithm ids, rotation, session scopes and the server's policy
- Kept in step with that contract: the login key selection and recovery paths (decisions 5 and 6: revoked keys never eligible, retired-only offers to current media or owner recovery, spare labels), host pinning and its cross-organization gate (decision 7: pending enrollment, only active records of another organization block a first pin, tombstones need `reclaim`) and the `reclaim` proof (decision 8) are stated identically in Castmill's `DEVICE-KEYS.md` ("Login", "Castmill OS extras", "Registration"). A change to one is made in both in the same round.

## Context

Each output's Castmill `hardware_id` is `<machine ID>-<connector>`, with the machine ID random in `/data/castmill/state/machine-id`. A reinstall or factory reset wipes `/data`, so every output must be paired again, which doesn't work for a fleet of thousands.

Castmill is replacing the bearer token with key-based login: the device signs a server challenge on each connect with a private key that never leaves it. On Castmill OS the key is derived from a secret held in the hardware, so a reinstalled PC derives the same key and logs in. The algorithm and key storage must be able to improve later (a TPM key, post-quantum) without losing the identity or reinstalling, so nothing security-relevant may be fixed by the installer or a write-once store.

Hardware facts:

- **Values readable from the hardware can't be the root.** SMBIOS UUIDs, serials, MACs and the Pi serial are printed on labels and are often batch placeholders ("Default string", AMI's default UUID, QEMU's default MAC).
- **What survives a reinstall:** UEFI NV variables and the TPM (if enabled) on x86; the OTP device private key on the Pi 5 and CM5.
- **The Pi's OTP key** is exposed by the `raspberrypi,rpi-otp` nvmem driver. Its device tree node is `nvmem_priv`, but the device is `nvmem_priv0` (root 0400), found by that node with the name as fallback. It is read-only unless `dtparam=nvmem_priv_rw` is set. On the Pi 5 and CM5 the block is 16 rows; `rpi-otp-private-key` uses rows 0–7 (256 bits) by default. nvmem gives rows as native-endian 32-bit words.
- **The firmware mailbox `/dev/vcio`** reads and writes the same rows without the dtparam, and `udev-rules-rpi` gives it to group `video` (the player's).
- **efivarfs is mounted by systemd PID 1** from its built-in table, so masking its mount unit has no effect. Its files are mode 0644. Every non-whitelisted variable is immutable (`FS_IMMUTABLE_FL`), even one created later: rewriting or deleting it needs the flag cleared, which needs `CAP_LINUX_IMMUTABLE`. An unmounted efivarfs also gives `ENOENT`.
- **Physical access defeats every store** until Secure Boot is decided (spec 04). NVRAM can be cloned from a "golden" unit.
- **Intel connector names are not physical ports.** They follow driver initialisation order, which a BIOS update or the i915→xe move can change. One DP++ DDI gets both a `DP-n` and an `HDMI-A-n` connector. The Pi 5's `HDMI-A-1` and `HDMI-A-2` are fixed.

## Decision

### 1. A root `K` per device, held in hardware, with a self-healing copy on disk

`K` is a 32-byte secret. `pc_id` is the PC's public ID, 32 lower-case hex characters. For a fresh device `pc_id = hex(HMAC-SHA256(K, "castmill-os/pc/v1")[:16])`; a migrated device keeps its legacy machine ID (decision 7). A record is JSON `{v: 1, k, pc_id, check, fp}` with `check = HMAC-SHA256(K, "castmill-os/store-ok/v1|" + pc_id)[:16]`, where `|` is a literal byte and `pc_id` is the hex string.

| Store | What it holds |
|---|---|
| **x86 EFI variable** `CastmillIdentity-<Castmill GUID>` (NV, BS, RT) | The record, with the **board fingerprint** `fp`. |
| **Pi 5 / CM5 OTP** | Only a 256-bit secret `S` in rows 0–7, in `rpi-otp-private-key`'s format: `S = BE32(row 0) ‖ … ‖ BE32(row 7)`, each nvmem word byte-swapped on arm64 (pinned by a test). `S` is a valid P-256 scalar, so the firmware's crypto services can use it. `K = HMAC-SHA256(S, "castmill-os/root/v1")`. No ID, check, algorithm or label. |
| **Disk copy** `/data/castmill/identity/root` (root 0600, in a root 0700 directory) | The record. On a Pi also `S` (only a record made from an `S` can go to OTP; on load `K` must equal `HMAC(S, …)`) and the OTP state, `ok` or `damaged` with a hash of the rows. |

A tmpfiles `d` line sets the directory's owner and mode, also on an existing one. After a rollback, an older release's tmpfiles hands it back to `agent`: the file stays root 0600, but `agent` could delete it.

**The fingerprint** holds `SHA-256("castmill-os/fp/v1|<field>|<value>")[:8]` of the SMBIOS system UUID, the board serial and the onboard NIC's MAC (on a Pi, the serial and `eth0`'s MAC). Placeholders (all-zero or all-F, "Default string", AMI's UUID, QEMU's MAC and similar) are left empty. The MAC is that of a wired, non-USB, non-wireless interface with a burnt-in address (`addr_assign_type` 0), so a randomized MAC never counts.

**Another board** means two values known on both sides differ, or the only such value is the UUID or serial and it differs. A MAC alone never decides.

On a Pi whose disk copy is lost, a legacy `pc_id` is not in OTP, and the service has no network. `identity init` then takes `HMAC(K)` as `pc_id` but leaves it unsettled and doesn't save the disk copy, so a reboot asks again: `info` reports `pc_id_lookup`, and `sign` is refused until it is settled. The agent asks Castmill's host lookup for every host kid this release can derive (from `keys`), including older labels. It passes the unique returned `pc_id` to `adopt`, or none only after all lookups succeed and return no match. A failed lookup or conflicting IDs leaves the ID unsettled for retry or owner recovery. The ID is public. A wrong answer names a `pc_id` pinned to another host key, so Castmill refuses its registrations and logins.

**`identity init` on each boot:**

1. **A valid hardware root** (an EFI record from this board, or non-zero OTP rows): use it, and rewrite the disk copy if needed. On a Pi:
   - a disk copy that marks the rows `damaged` with the same hash wins over them;
   - rows that differ from the `S` of this board's disk copy come from an interrupted write or from something else (the mailbox). The disk copy is kept, `id_source_error` says so, and the rows are never written again. Rows are adopted only without a usable disk copy from this board.
2. **Hardware root confirmed absent, valid disk copy from this board:** use it, and write it back when 1a allows. A BIOS update that wipes the variable changes nothing.
3. **Clone tripwire (x86):** the EFI record is from another board. It is ignored, the disk rules decide, and 1a replaces it with this board's root. When that gives a fresh record, `id_source=efi_recreated`.
4. **Disk copy from another board, no hardware root:** the disk moved to another PC. Create a fresh record (decision 8). The legacy `state/machine-id` came with the disk and is not adopted.
5. **Nothing valid:** a fresh record, taking the legacy machine ID as `pc_id` only when there is no disk copy at all. An invalid disk copy is replaced, and reported.

**Absent is not failed.** Only these count as absent:

- **EFI:** `ENOENT` after `statfs` confirms an efivarfs mount. Without `/sys/firmware/efi` there is no EFI store; with it but no mount, that is an error.
- **OTP:** all-zero rows. A missing OTP device on a Pi 5 is an error.

A hardware record that is invalid (bad check, unparseable) or has an unknown `v` (a rollback after a newer release) is an error too: never used, overwritten or replaced. The service uses the matching disk copy and reports `id_source_error`; a disk copy with an unknown `v` gives no identity. Read errors are retried with backoff. An error never creates a new root.

**1a. A hardware store is written** only when Castmill's login answer says `persist: true` (it accepted this PC's host key), on a production image and a committed slot, into a store that is empty, holds this root, or holds a valid EFI record from another board (step 3). An invalid record or one with an unknown `v` is never overwritten.

- **Committed** means `health.OnTrial(update, booted)` is false, with `booted` from `rauc.slot=` on `/proc/cmdline`. Not RAUC's boot status: on GRUB, mark-active sets `X_OK=1` before a trial commits. An unreadable `update.json` is never committed.
- **EFI write:** clear the immutable flag (`FS_IOC_SETFLAGS`) if the variable exists, open with `O_WRONLY|O_CREAT` and no `O_TRUNC`, write the attributes (`0x7`, LE32) and payload in one `write`, set the flag again, read back.
- **These gates are not a security boundary.** `persist` and `otp_allowed` are relayed by the renderer and the agent, and `update.json` is agent-writable, so code running as `agent` can trigger a hardware write, including the one-time OTP burn of the device's own `S`. The gates stop mistakes, not attacks. The only gate agent code can't forge is the kernel's: without `dtparam=nvmem_priv_rw`, nvmem refuses every OTP write. The image adds it only in the release that enables OTP writes.

**1b. Pi OTP is written once, and holds only entropy.**

- `castmill.conf` `[identity] pi_otp = auto|off`, default `auto`. The write also waits for Castmill's per-organization `otp_allowed`, off until the spare-Pi test passes.
- `S` is written only into all-zero rows, then read back. If they differ, the state is `otp_damaged`: the disk copy records the rows' hash, the device runs on it, and OTP is never touched again.
- Non-zero rows on a device with no disk copy are used, whether Castmill or an integrator wrote them. `pi_otp = off` ignores them.
- Rows 8 and above are never written.
- `/dev/vcio` is root-only (a udev rule after `99-com.rules`, with `:=`).
- **Secure Boot later.** The firmware can compute an HMAC-SHA256 with the OTP key without exposing it to Linux (`rpi-fw-crypto`). If its construction matches `K`'s (checked on the spare Pi), a Secure Boot release can lock OS read access and keep `K`; if not, it adds a derivation by rotation. Either way the burned rows stay usable.

**1c. Development images** never touch the production root. They use `CastmillIdentityDev-<GUID>` and `identity/root-dev`, force `pi_otp = off`, and never write a hardware store, so their root lives on disk only.

`id_source` is `efi | otp | data | efi_recreated | otp_damaged`, with `id_source_error`. The agent reports it, with each output's connector, port key and EDID hash, in its `hardware_info` and `castmill-agent status`. These fields stay agent-side: the device app drops them, because Castmill rejects device info with unknown keys. The dashboard view needs Castmill work.

### 2. Only a root service holds `K`, and it signs

`castmill-identity.service` (`castmill-agent identity`) is a long-lived root service, started before the agent. It holds `K` in memory, writes it only to its stores, and never writes a private key anywhere. It is part of the release, so a new derivation arrives by OTA.

**The socket.** `/run/castmill-identity/socket`, root:`castmill-id` 0660, with JSON requests (Go `net` and `encoding/json`). `castmill-id` is a new group whose only member is `agent` (`agent` and `player` share the group `castmill`). The service also checks the peer's uid with `SO_PEERCRED`: only root and `agent` are served.

**efivarfs.** `castmill-efivars-off.service`, an early oneshot, unmounts the global `/sys/firmware/efi/efivars`. The identity service sets `PrivateMounts=yes` and mounts its own. The agent, session and player units keep `InaccessiblePaths=-/sys/firmware/efi/efivars` (and `-/dev/vcio` for the session and player) as defence in depth. Nothing else needs efivars at run time (GRUB and RAUC use grubenv; no fwupd, efibootmgr or bootctl).

**Sandbox.** Capabilities `CAP_SYS_ADMIN`, `CAP_LINUX_IMMUTABLE` and `CAP_CHOWN`; only `/data/castmill/identity` is writable (and no longer by the agent unit). `PrivateNetwork` is not used: its sysfs shows only `lo`, so the fingerprint would lose the NIC's MAC. `RestrictAddressFamilies=AF_UNIX` and `IPAddressDeny=any` keep the service off the network instead.

**Requests.** The service builds every message itself, in Castmill's format, with the origin from the provisioned Castmill URL.

| Request | Answer |
|---|---|
| `info` | `pc_id`, outputs with port key, connector and EDID hash, `id_source`, `pc_id_lookup`. |
| `keys{port}` | Public keys of that output and the host for every label this release knows, with minimum releases. Derived on request, so a hot-plugged output gets keys. The port must exist under `/sys/class/drm`; a host-only request without a port returns the host keys for lookup even with no output attached. |
| `sign{purpose, subject, nonce, port, kid, host_kid}` | Only `register`, `login` and `upgrade`, signed with the output's key. The subject is the output's `hardware_id`; `login` and `upgrade` also accept a device UUID. For login, `kid` is the challenge's selected kid (decision 5); for other challenges it is `pending_kid` if set, else `active_kid`. `host_kid` is the challenge's `host_kid`. The service refuses a signing kid it can't derive; login does not sign with or require the host kid. Without them (a first registration) it uses the release-1 labels. For `register` it adds the **host signature**: `purpose=host`, the same subject and nonce, `kid` = the host kid, `extra` = the output kid. `host` is never signed alone. |
| `reclaim{port, nonce, registration_id, destination, kid, host_kid}` | A distinct host-key reclaim authorization, only under the trusted boot/reset gate in decision 8. Normal registration signatures never authorize supersede. Refused until step 3. |
| `rotate{subject, port or host, accept, active_kid, nonce}` | A new key from the service's own labels if the rotation gate (decision 6) allows, with `sig_old` and `sig_new`. Refused until step 3. |
| `enroll{subject, nonce}` | The enroll message (decision 7) over the service's own port map. Refused until step 3. |
| `adopt{pc_id}` | Only while `pc_id_lookup` is set. Takes the `pc_id` Castmill's host lookup returned, or keeps `HMAC(K)` when it returned none, and writes the disk copy. Refused until step 3. |
| `duplicate_prepare{host_kid, nonce}` / `duplicate_resolve{authorization}` | Prepare and apply the constrained duplicate switch in decision 7; never accepts a caller-chosen ID. Refused until step 3. |
| `persist{persist, otp_allowed}` | Writes the hardware store when 1a allows it, or says why not. |

For `rotate` and `enroll` the subject is the device UUID the device app got from its login; the service checks only its format, and Castmill rejects a subject that isn't the session's (or, for `enroll`, the bearer token's) device.

**Image tests** (`scripts/test-identity-image.sh`): only root reads the EFI variable, the disk copy and `/dev/vcio`; `/run` holds no private key; a Pi 5 has `nvmem_priv`.

### 3. Output IDs follow the physical port

The `hardware_id` suffix is a **port key**. The primary card has `boot_vga`, or else is the only non-USB card or `vc4-drm`'s, never chosen by card number. On every non-primary card, prefix the driver and append the stable card bus id to the key below (`udl-DVI-I-1@1-1.2:1.0`), even when there is no collision. For Intel i915 and xe use the common prefix `intel` instead of the driver name, so a secondary Intel port keeps the same key across the driver transition (`intel-DP-DDI-B@<bus-id>`). If a non-primary card has no stable bus id, its outputs get no keys.

- **Intel (i915, xe):** the connector type plus the DDI, `DP-DDI-B` and `HDMI-A-DDI-B` (one DP++ DDI has both). The DDI comes from `ddc/name`: a DP AUX adapter (`AUX B/DDI B/PHY B`) or an HDMI GMBUS pin (`i915 gmbus dpb`, also under xe).
- **Anything else:** the connector name.
- **DP-MST:** the connector name. `PATH` is a KMS property that sysfs doesn't show.
- **Collisions:** a key still shared after these rules is left empty, and that output gets no keys. Adding or removing another adapter never changes an existing non-primary card's key; moving it to a different bus port can.

The connector name stays the display label. Castmill flags "outputs swapped?" when a record's EDID moves to another output. Walls reference outputs by port key.

### 4. Derived values and versioned key derivation

| Value | Derivation | Secret? |
|---|---|---|
| `pc_id` | in the record, or `hex(HMAC(K, "castmill-os/pc/v1")[:16])` | No. Keeps the `<32 hex>` host format that `os_displays.ex` and ADR-0013 rely on. |
| `hardware_id` | `pc_id + "-" + port_key` | No. |
| device name | Unchanged for now: `"castmill-os-"` + the machine ID's first 8 characters. A rule from `pc_id` would rename devices. | No. |
| a key seed | `HKDF-SHA256(IKM=K, salt="", info=label, L=32)` | Yes. Never leaves the service. |

A key label is `castmill-os/key/v<n>|<alg>|<scope>|<port>`, where `<scope>` is `output` or `host` and `<port>` is the port key (`-` for the host). Port keys may not contain `|`. Release 1 (0.8.0, the first with the identity service) ships `castmill-os/key/v1|Ed25519|output|<port_key>` and `castmill-os/key/v1|Ed25519|host|-`, with `ed25519.NewKeyFromSeed` (Go standard library).

Rules that keep this upgradeable:

- **A key's identity is its public key**, `kid = base64url(SHA-256(SPKI DER))`. IDs don't depend on any key, so changing the key never changes the device.
- **A new algorithm or derivation is a new label**, never a changed one: `v2`, or `|ML-DSA-65|` (Go 1.27 `crypto/mldsa`, from the 32-byte seed). Each label has a minimum release, hard-coded in the service.
- **Each component of a hybrid key gets its own label**, never a standalone key's, so the classical half can't stand in for an existing key.
- **The service keeps every derivation it ever shipped**, so it can sign with whatever key Castmill has as active.
- **A spare label is always shipped.** Every release carries at least one unused output and host label beyond the newest it ever activates, so a device whose only supported key is revoked can still derive a fresh key for the owner-approved recovery of decision 4's revocation path; a release with no unused label left needs current media first, as for old media (decision 6).
- **Keys are made from seeds, never from a seeded random reader.** Go 1.26 ignores the `rand` argument to `GenerateKey`.
- **Pinned test vectors** (a fixed `K` and `S`, `pc_id`, `check`, each label's SPKI and kid, a signed message) fix every hash input. CI runs them under the Go of `agent/go.mod`'s `toolchain` line (the image's), and the castmill-agent recipe fails when `go env GOVERSION` differs.

### 5. Login: the key is the credential, and a reinstall just logs in

The device app gets these bridge methods (bridge version bump); the agent forwards them to the service:

- `identity()` → `{pc_id, hardware_id, port_key, connector, id_source}`.
- `auth_keys()` → `[{scope, kid, alg, spki, storage: "os_root", derivation}]`.
- `auth_sign({purpose, subject, nonce, kid, host_kid})` for `register`, `login` and `upgrade` only.
- `auth_rotate({subject, scope, accept, active_kid, nonce})`, `auth_enroll({subject, nonce})`, `auth_persist()` and `auth_upgrade_ready()`.
- `auth_reclaim({nonce, registration_id, destination, kid, host_kid})` forwards the reclaim challenge to the root service for this output.
- `auth_duplicate_prepare({host_kid, nonce})` and `auth_duplicate_resolve({authorization})` relay the duplicate switch in decision 7 through the agent to the service.

The renderer carries payloads between Castmill and the agent. It never chooses a key or the bytes that get signed, so XSS in the device app can't endorse an attacker's key.

For login the device app offers the output kids this release can derive when requesting a challenge. Castmill selects a supported pending kid if present, otherwise a supported active kid; a retired kid is never selected (decision 6). The challenge identifies the selected kid, its session scope and `host_kid`; the app passes that kid to the service, which never guesses between derivations. Revoked keys are never eligible: a revoked kid in an offer is ignored for selection. If the offer has no eligible kid, Castmill decides by what the offer holds of that record: when every one of the record's offered keys is retired (none revoked), it answers `key_retired`, and the device needs current media if the record's active key is a derived (`os_root`) key a newer release can derive (decision 6), or the owner recovery path if it can't be derived (a TPM key lost to `TPM2_Clear`, §9). Every other offer with no eligible kid (a revoked key of the record, alone or with unused spare-label keys, or no key of the record at all) gets the owner recovery path, which binds one of the offered unused derived keys (the spare label, decision 4). An offer with no unused derived key (only a revoked key, from a release without a spare label) gets `key_rejected` with that reason: the device needs current media, whose spare label then provides the key the owner recovery binds. Retired and revoked keys never authenticate on any of these paths. The device signs on **every connect** over a single-use nonce; no timestamps, so a wrong clock doesn't matter.

**After a reinstall** the device app has no credentials. It asks for a `login` challenge with `subject = hardware_id`, signs it with the selected derived output key, and Castmill answers with the `device_id` and a session. Channels, schedules, tags, automations and walls are all still there. Castmill's recovery window is not used for a reinstall that can derive the active key; one from media older than the last rotation goes through decision 6.

### 6. Bindings on Castmill, rotation and A/B safety

- **Host pinning.** A registration for `<pc_id>-<port>` carries a host-key signature. **Only claimed records and tombstones pin a host key**, never pending registrations, so an outsider who knows a `pc_id` can't squat it. A pending registration with another host key just gets its own pincode, and its claim is refused while a record or tombstone under that `pc_id` has another host key. `host_devices` counts only records with the requesting host key, which ends today's cross-organization wall freeze.
- **Host lookup.** Castmill searches current record and tombstone pins and retained host-key aliases, returning the matching public `pc_id` or no match. Multiple distinct matches are a conflict, not a choice of ID. Lookup does not authenticate the caller or grant access to the records.
- **Tombstones.** Release and supersede keep `(hardware_id, host kid, output kid)`; a later registration must match them.
- **Rotation with continuity, started by the agent.** The service signs `rotate-old` only for a new key it holds, and `rotate-new` with that key. An output's new key becomes active on its first login. A host rotation commits in the rotation transaction: the service derives both keys, so a lost answer loses nothing, and the next challenge's `host_kid` says which key is pinned. Castmill moves the pin of every record and tombstone under that `pc_id` to the new key. In the same transaction it retains the retired host kid as a lookup-only alias for that `pc_id`; aliases are not pins and grant no authentication, registration or rotation rights. Keep aliases across subsequent rotations while that host's records or tombstones remain, and remove the old host's aliases when owner recovery replaces that host identity.
- **The rotation gate.** The service offers a new label only when the booted slot is committed (as in 1a) and the other slot's release is at or above the label's minimum release. A fallback can therefore never land on a release that can't sign with the active key. Castmill stores each key's minimum release and refuses OS targets below the active key's. The trial-boot test matrix gets "rollback after a rotation".
- **No login with a retired key.** A device reinstalled from installer media older than its last rotation can't derive its active key, and a retired key never logs in, not even for a `maintain` session: older installers can't select it reliably, and a retired key that can still log in is a standing risk. The device gets `key_retired` and shows "waiting for owner". Its way back is installing current media: any release whose service derives the record's active output and host keys logs in normally, with no owner window and no other key. The dashboard tells the owner which release that needs, and the rotation gate (both A/B slots at or above the label's minimum release) means an OTA fallback can never cause this; only reinstalling from older installer media can.

### 7. Migration: legacy devices keep their IDs and their records

On the first boot of this release with a legacy `state/machine-id` and no disk copy, `identity init` creates `K` and takes the legacy ID as `pc_id`. A device installed with this release gets the root's `pc_id` as its machine ID. Then, over the device app's existing bearer token:

1. **Enroll.** A claimed record whose `hardware_id` has this `pc_id` enrolls the PC. The enroll message (`purpose=enroll`, `extra = base64url(SHA-256(port map))`, where the port map is the sorted lines `<connector> <port_key> <output kid>`) is signed by the host key. Castmill records the enrollment (host key and port map) as pending and changes nothing else yet. Enrolling alone doesn't pin the host key: a `pc_id`'s first host key is pinned only by a claim that carried that host key's proof, or by an organization admin confirming it in the dashboard, so the order in which PCs enroll can't decide who owns a host. A first pin is accepted only when no other organization holds an active (unreleased) record with that `pc_id`; such legacy records are an ownership conflict that stops the pin until that organization releases them or its admin confirms the same host key, so an unpinned ID is never treated as unowned. Tombstones are released ownership, not a conflict: superseding one, in any organization, needs the `reclaim` proof under the trusted reset gate of decision 8, as for any reclaim. **Only when the pin is confirmed** does Castmill rename that organization's records and layout outputs from `<pc_id>-<connector>` to `<pc_id>-<port_key>`, using the confirmed enrollment's port map, in one transaction per PC; a pending enrollment from another host key (a clone) is discarded with no effect. Until then `os_displays` accepts both suffix forms for that host. The service offers `enroll` only when the booted slot is committed (as in 1a) and both slots hold a release that resolves walls by port key, so a fallback never receives output names it can't resolve. After enrollment Castmill refuses OS targets for that PC below that release.
2. **Upgrade.** Only after the pin is confirmed, each output upgrades its own record from bearer to its derived key when Castmill's answer offers `upgrade` (Castmill's `upgrade` flow). When the key commits, Castmill clears that record's token.
3. **Persist.** Only after the pin is confirmed, the login answer carries `persist: true`, and the record is written to hardware (1a). Reinstall coverage (decision 5) applies to records of a confirmed pin; until then a reinstalled PC pairs again.

**Rollback safety.**

- `state/machine-id` is never moved or deleted, so an older agent reports the same host. `castmill-data-setup`'s last-resort recreate of `/data` keeps it and `identity/`.
- **`auth_upgrade_ready` gates enrollment and the first key:** the booted slot is committed and both slots hold a key-capable release that resolves port keys. Devices installed fresh with a key-capable release register with a key and never have a token.
- Castmill refuses to target a release older than the active key's minimum release.
- Releases before 0.8.0 reject a `castmill.conf` with `[identity]` as a whole (unknown keys).

**Duplicates.** If a second PC enrolls the same legacy `pc_id` with another host key before either has upgraded (a pre-migration clone), Castmill pins nothing, leaves both on bearer and marks the records "two PCs share this ID". The owner picks the PC that keeps the records. The other is told `duplicate`, switches to `pc_id = HMAC(K)` and registers its outputs as new devices. **Late duplicate:** once a host key is pinned for that `pc_id`, the records stay as they are: another host key's enroll is refused with `duplicate`, a retired token from it is answered `duplicate` and sets `key_conflict`, and the PC switches to `pc_id = HMAC(K)` and registers its outputs as new devices. It replaces the pinned PC only through owner-approved recovery (decision 8). A clone never writes a shared ID into hardware.

**Duplicate switch.** A plain relayed `duplicate` response is not authority to change the ID. Castmill identifies the conflicting host kid and issues a single-use nonce for this switch. The app passes them through the agent to `duplicate_prepare`. The service refuses an unknown kid and returns its current `pc_id`, derived `HMAC(K)` ID, a fresh local nonce and a host-key proof binding both IDs and both nonces. The app relays the proof to Castmill. Castmill verifies the proof and binds it to the rejected enrollment or retired-token attempt; for a pre-migration clone it authorizes only the PC the owner chose to move, and for a late duplicate only the rejected host. Castmill signs a single-purpose authorization binding its origin, both IDs, that exact host kid and both nonces. The app relays it through `auth_duplicate_resolve` and the agent. The root service verifies the signature against a root-owned trust anchor for that provisioned origin, checks every binding against its pending request and own derivations, and refuses an absent, invalid, stale or mismatched authorization. The anchor must be provisioned independently of the renderer and agent, and be replaceable by an authenticated OS update; without it the switch fails closed. This capability and anchor provisioning must ship before Castmill enables the duplicate flow.

The switch starts only on a committed slot when both slots understand the journal and protect it from the agent. The service atomically and durably journals the authorized transition before changing the record, blocks signing and registration while it is pending, recomputes `check` for the derived ID, and durably writes the disk copy. If a valid same-root EFI record holds the old ID, it must also update and read back that record before completion. This authorized rewrite is an exception to 1a's login-acceptance gate, not permission to create a hardware record: the production and committed-slot gates still apply, and an invalid or unknown record is never overwritten. OTP holds no ID and is not rewritten. On restart a valid pending journal takes precedence over the old hardware record; the service resumes the transition and refuses signing and new registrations until disk and any existing EFI record agree. An unavailable or failed write leaves the journal pending and reports an error, never success. Completion consumes the pending request; retries are idempotent and cannot authorize a different transition. Only after completion does the app refresh `identity()` and register new outputs. `state/machine-id` is never changed, so older agents retain their rollback identity. The journal and record are root-owned and protected against modification by the agent.

The guarantee starts at migration. The dashboard shows identity coverage per device and fleet.

### 8. Real identity changes and reclaim need someone

**A real identity change** (a disk moved to another board, or both stores lost while `/data` survived) gives new keys. The device app's login with its old `device_id` is rejected, and it asks for recovery naming that `device_id`, through Castmill's owner-opened window, per PC: approval binds the new host key and every output key in one transaction, including the layout host. It is marked a conflict, and can't be bulk-approved, when the old identity connected in the last 15 minutes.

**Reclaim and resale** need someone at the device. `[identity] pair_as_new = true` is honoured only from the boot partition's `castmill.conf`, and only when `castmill-data-setup` made `/data` new in this boot after an installation or a factory reset requested on the boot partition. A USB stick is ignored for this key. The root-owned early boot setup must independently read the boot partition and create a root-only, boot-scoped authorization marker recording both that option and why `/data` was recreated; only `fresh` and `reset-boot` count. A remote reset, filesystem repair, missing or malformed marker, or caller-supplied flag never permits reclaim. The marker's directory and contents, the boot partition and its backing block device must be inaccessible for writes by the agent, renderer and player, including through privileged helpers; discard the marker on reboot. The signer reads this marker itself, not a relayed setting. Until these protections and the server enforcement below ship together, supersede via this flow is disabled.

The device asks for a pincode with its same keys. For an existing record or tombstone, Castmill requires a separate `reclaim` proof in addition to the ordinary registration and host proofs, whether the old record is active or released. The root service signs a domain-separated message with the host key only if the marker permits it. The message binds Castmill's origin, a fresh single-use server nonce, registration ID, destination organization, `hardware_id`, host kid and output kid, all in Castmill's canonical signed format. The service derives the IDs and keys itself and rejects mismatches. Castmill verifies the proof against the existing host pin and the exact pending registration and destination, consumes the nonce atomically, and rejects missing, stale, replayed or mismatched proofs; ordinary registration or login signatures cannot be substituted. It rechecks the pending claim and pin when superseding. Claiming it notifies the old organization at once, and the supersede takes effect after the old record has been offline for 24 hours (or at once if released). Until then the keys stay in the new registration only, and a login by those kids still resolves to the old record. The supersede moves the key rows and writes the tombstone in one transaction. **Release** deletes the record and keeps the tombstone; the device's next login fails and it asks for a pincode.

This gate prevents a remote agent or renderer from manufacturing a reclaim opportunity on a normal boot, not from using one that was legitimately opened by a local reset during that boot. The pincode must still be claimed by the intended owner; root compromise or booting other media remains outside this protection.

### 9. Upgrades that need no reinstall

A new derivation or algorithm (ML-DSA-65 with Go 1.27, a hybrid later) is an OTA release plus Castmill policy and a rotation. A weak algorithm is retired by policy. A new protocol version is listed in the challenge (`v` is in every message), and a new record format by the record's `v`.

**The TPM path.** A TPM key can't be Ed25519 (PC Client TPMs do P-256 and RSA-2048) and can't be derived from `K`. Once Secure Boot is decided, a release adds the TCG drivers and a TPM client to the service, which creates a P-256 key (`ESP256`, storage `tpm`) at a fixed persistent handle and introduces it by a rotation signed by the derived key. A `TPM2_Clear` loses it, and the device then needs the owner window. Attestation can later make the `tpm` claim verifiable.

## Consequences

- **Reinstalls keep records.** A reinstall, factory reset, disk swap or NVRAM wipe on a migrated device keeps every output's record, with no action from the owner, when the installed release can derive the active keys. A reinstall from installer media older than the last rotation waits until current media is installed (decision 6).
- **No reusable secret crosses the wire**, and Castmill stores public keys only. A leaked `hardware_id` or `pc_id` grants nothing.
- **Nothing security-relevant is fixed by the installer or by OTP.** Algorithms, derivations, the protocol version and the key's storage can change by OTA plus Castmill policy. The Pi's OTP holds only entropy in the standard layout.
- **What this does not protect against:**
  - **Someone who boots their own media, or code running as root.** They can read `K` and act as the device at any time. On a Pi, `K` can never be changed. The defences are owner-visible login events, revoke, the 24-hour supersede delay, and later Secure Boot with a TPM key.
  - **Code running as `agent`, or XSS in the device app.** It can get login signatures while it runs, but can't copy a key or endorse a foreign one. A reboot after the fix ends its use of the signer, but not the sessions it already received: those work for up to their hour, wherever they were copied. Revoking the key ends them at once: Castmill re-checks the key on every use and stops open channels (Castmill's note). The device then recovers with the next derivation label. It can also trigger a hardware write of the device's own root (1a). On a Pi recovering from OTP it can pass a wrong `pc_id`. Castmill then refuses that PC until a factory reset repeats the lookup.
- **What still comes back as a new device:** a board or CM5 swap; NVRAM and `/data` both lost; a port key that changes (a DDI the BIOS remaps); an MST output that is renumbered.
- **Build changes.** No new Go modules; `go.mod` gets a `toolchain` line. The Pi kernel builds `NVMEM_RASPBERRYPI_OTP` in, so the device exists when the service starts. The global efivarfs mount goes away. A new group `castmill-id` and a `/dev/vcio` udev rule.

## Alternatives considered

- **A hashed bearer secret, a recovery window for reinstalls, or timestamps instead of nonces.** Replayable, an owner action per reinstall, and broken by wrong clocks. (Reinstalls from media that can derive the active keys need no owner action; older media needs current media, not a recovery window.)
- **One fixed algorithm, or algorithm data, an ID or a check field in OTP.** Every change would need a reinstall or be impossible on a Pi, and a non-standard layout could block Raspberry Pi's own Secure Boot tooling.
- **Derived private keys in `/run` for the agent,** or a per-PC output secret handed to the agent. Simpler, but code running as `agent` could copy every key this release knows, including those for future rotations.
- **Masking the efivars mount unit.** It doesn't stop PID 1 mounting efivarfs.
- **A retired key that may rotate, or log in at all.** A leaked retired key could then rotate the device to an attacker's key, so a retired key can't log in, not even for a `maintain` session.
- **An automatic switch to a new `pc_id` on a duplicate.** Anyone who knows a `pc_id` could trigger it; the owner decides.
- **A TPM root in 1.0.** Without Secure Boot root can still use it. It arrives later by rotation.
- **`pair_as_new` from a runtime USB stick**, or a veto for the old organization on supersede. The first makes a takeover a one-minute job; the second lets a hijacker block the owner.

## Implementation plan

Each step ships on its own. An older Castmill keeps working with the new agent, because hardware writes, key upgrades and rotations wait for Castmill's answers.

1. **Done (PR #45), `fix(os)`:** data-setup keeps the identity and its marker; a root-only identity directory; `castmill-efivars-off.service`; `/dev/vcio` root-only; `InaccessiblePaths`; the Pi's OTP driver built in.
2. **Done (PR #45), `feat(agent)`:** `agent/internal/identity`, `castmill-identity.service` and its socket, `id_source` and per-output ports in the agent's `hardware_info`, `[identity] pi_otp` and `pair_as_new`, the toolchain check, `health.OnTrial`, `scripts/test-identity-image.sh`. `hardware_id` and the device name don't change; `rotate`, `enroll` and `adopt` are refused; Castmill doesn't send `persist` yet, so nothing is written to hardware, and `dtparam=nvmem_priv_rw` is not set.
3. **`feat(agent,player)`:** the bridge methods of decision 5 with a bridge version bump, `rotate` and `enroll` in the service, `adopt`, the duplicate switch and authorization verification, the agent's host lookup and the `sign` refusal while `pc_id_lookup` is set, the rotation gate, `auth_upgrade_ready` (which gates `enroll` too), and the reclaim marker and proof gate with Castmill's verification. The agent switches to port keys only after Castmill confirms the enrollment. It can ship before Castmill's server PR: the device app uses the methods only when both sides support them. Add "rollback after the identity switch", "rollback after enrollment" and "rollback after a rotation" to the trial-boot test matrix. Test adapter addition and removal and secondary Intel i915-to-xe transitions; duplicate authorization rejection, interrupted writes and restart, EFI and OTP paths, and rollback with the legacy machine ID; reinstall after host and output rotations with older media, lookup failure and conflicting aliases, and refusal of revoked and TPM-retired keys. Test reclaim on fresh and boot-reset boots, and rejection for remote reset, missing or forged marker, unauthorized boot-device writes, ordinary registration proofs, altered destination or IDs, and replayed nonces. `dtparam=nvmem_priv_rw` comes with the release that enables OTP writes.
4. **`docs`:** ADR-0013, `factory-reset.md`, `pairing.md`, `castmill-integration.md` and the affected specs. Pending hardware tests: the image test on the VM, an Intel PC and a Pi 5; the EFI variable across a BIOS/ME flash; DDI names across a BIOS update; on a spare Pi 5, an OTP write and read-back, the byte order against `rpi-otp-private-key`, and `rpi-fw-crypto` HMAC.
5. **Later, each an OTA release:** `go.mod` to 1.27 and an ML-DSA-65 label; the TPM key; `id_source` and the outputs passed on to Castmill once it accepts the keys.

## Open questions for the product owner

1. **Pi OTP:** `auto`, gated by Castmill's `otp_allowed` and off until the spare-Pi test passes, or only when provisioning opts in?
2. **x86 root:** the EFI variable on every PC for 1.0, with the TPM key added later by rotation?
4. **Reclaim:** `pair_as_new` only from the installer or the factory-reset flow, with a 24-hour supersede delay? Should the superseded organization keep the orphaned record?
5. **"Replace hardware"** (move a record to a new board): needed for 1.0, and in bulk for a site?
