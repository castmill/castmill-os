# ADR-0016: Persistent device identity

- Status: Proposed
- Date: 2026-12-15
- Changes: [ADR-0013](0013-video-walls-from-castmill.md) (how a PC's host and its outputs are identified and checked), `docs/operate/factory-reset.md` (reclaim and resale)
- Depends on: Castmill's device-key login (Castmill `agents/systems/DEVICE-KEYS.md`), which defines the signed message, the algorithm ids, rotation, session scopes and the server's policy

## Context

Each output's Castmill `hardware_id` is `<machine ID>-<connector>`, with the machine ID random in `/data/castmill/state/machine-id`. A reinstall or factory reset wipes `/data`, so every output must be paired again, which doesn't work for a fleet of thousands.

Castmill is replacing the bearer token with key-based login: the device signs a server challenge on each connect with a private key that never leaves it. On Castmill OS the key is derived from a secret held in the hardware, so a reinstalled PC derives the same key and logs in. The algorithm and key storage must be able to improve later (a TPM key, post-quantum) without losing the identity or reinstalling, so nothing security-relevant may be fixed by the installer or a write-once store.

Hardware facts:

- **Values readable from the hardware can't be the root.** SMBIOS UUIDs, serials, MACs and the Pi serial are printed on labels and are often batch placeholders ("Default string").
- **What survives a reinstall:** UEFI NV variables and the TPM (if enabled) on x86; the OTP device private key on the Pi 5 and CM5, which the `raspberrypi,rpi-otp` nvmem driver exposes as `nvmem_priv` to root only, writable only with `dtparam=nvmem_priv_rw`. Raspberry Pi documents this key as 8 rows (256 bits); the Pi 5 and CM5 size is confirmed on the spare Pi before the first write.
- **efivarfs is mounted by systemd PID 1** on every EFI boot, from its built-in mount table, so masking `sys-firmware-efi-efivars.mount` has no effect. Its files are mode 0644. Variables that exist at mount time are marked immutable (`FS_IMMUTABLE_FL`), so a rewrite must clear the flag first.
- **Physical access defeats every store** until Secure Boot is decided (spec 04). NVRAM can be cloned from a "golden" unit.
- **Intel connector names are not physical ports.** They follow driver initialisation order, which a BIOS update or the i915→xe move can change. The Pi 5's `HDMI-A-1` and `HDMI-A-2` are fixed.

## Decision

### 1. A root `K` per device, held in hardware, with a self-healing copy on disk

`K` is a 32-byte secret. `pc_id` (16 bytes) is the PC's public ID. For a fresh device `pc_id = HMAC-SHA256(K, "castmill-os/pc/v1")[:16]`; a migrated device keeps its legacy machine ID (decision 7). A record is `{v: 1, K, pc_id, check}` with `check = HMAC-SHA256(K, "castmill-os/store-ok/v1" | pc_id)[:16]`; a record whose check fails is never used.

| Store | What it holds |
|---|---|
| **x86 EFI variable** `CastmillIdentity-<Castmill GUID>` (NV, BS, RT) | The record plus a **board fingerprint**: hashes of the SMBIOS system UUID, the board serial and the onboard NIC's MAC. |
| **Pi 5 / CM5 OTP** | Only a 256-bit random secret `S` in the device private key rows 0–7, in the format `rpi-otp-private-key` writes. `K = HMAC-SHA256(S, "castmill-os/root/v1")`. No ID, check, algorithm or label. |
| **Disk copy** `/data/castmill/identity/root` (root, 0600) | The record plus the board fingerprint (on the Pi, the serial and the onboard MAC), and on the Pi the OTP state (`ok`, `damaged` with a hash of the rows, or `absent`). |

On a Pi whose disk copy is lost, a legacy `pc_id` is not in OTP. The service derives the host key from `K` and asks Castmill for the `pc_id` bound to it (Castmill's host lookup). The ID is public and Castmill stores it anyway.

**`identity init` on each boot:**

1. **A valid hardware root:** use it, and rewrite the disk copy if needed. On a Pi, a disk copy that marks the rows `damaged` with the same hash wins over the rows.
2. **Hardware root confirmed absent, valid disk copy with a matching fingerprint:** use it and write it back to hardware (1a). A BIOS update that wipes the variable changes nothing.
3. **Clone tripwire (x86):** two or more of the three fingerprint values in the EFI variable don't match the board. Ignore it, create a fresh record, report `id_source=efi_recreated`.
4. **Disk copy with a mismatched fingerprint, no hardware root:** the disk moved to another PC. Create a fresh record (decision 8).
5. **Nothing valid:** a fresh record.

**Absent is not failed.** Only `ENOENT` or all-zero OTP rows count as absent. On a read error, `identity init` uses the matching disk copy, retries with backoff and reports `id_source_error`. It never creates a new root because of an error.

**1a. A hardware store is written** only on a committed slot, on a production image, and after Castmill has accepted this PC's host key (the login answer says `persist: true`). Writes are idempotent. On x86 the service clears `FS_IMMUTABLE_FL` with `FS_IOC_SETFLAGS` (`x/sys/unix`, already a dependency), writes with the 4-byte attribute header, and sets the flag again.

**1b. Pi OTP is written once, and holds only entropy.**

- `castmill.conf` `[identity] pi_otp = auto|off`, default `auto`. The write also waits for Castmill's per-organization `otp_allowed`, which stays off until the spare-Pi hardware test passes.
- The service writes `S`, reads it back and compares. If they differ, the state is `otp_damaged`: the disk copy records it with a hash of the rows, the device runs on the disk copy, and OTP is never touched again.
- Rows that are non-zero on a device with no disk copy are used the same way, whether Castmill wrote them before a reinstall or an integrator programmed a device key. `pi_otp = off` ignores them.
- Rows 8 and above are never written.
- **Secure Boot later.** Raspberry Pi's firmware can compute an HMAC-SHA256 with the OTP key without exposing it to Linux (`rpi-fw-crypto`). If its construction matches `K`'s (checked on the spare Pi), a Secure Boot release can lock OS read access and still get the same `K`. If not, that release introduces a new derivation by rotation. Either way the burned rows stay usable.

**1c. Development images** never create, read or burn the production root. They use `CastmillIdentityDev-<GUID>` and force `pi_otp = off`.

`hardware_info` reports `id_source` (`efi | otp | data | efi_recreated | otp_damaged`, plus `id_source_error`), so the dashboard can show which screens won't survive a reinstall.

### 2. Only a root service holds `K`, and it signs

`castmill-identity.service` is a long-lived root service, started before `castmill-agent.service`. It holds `K` in memory, writes it only to its stores, and never writes a private key anywhere. It listens on `/run/castmill/identity.sock` (mode 0660, group `agent`) with JSON requests (Go `net` and `encoding/json`). It is part of the release, so a new derivation arrives by OTA like any other code.

**efivarfs.** `castmill-efivars-off.service`, a oneshot ordered before the identity service, unmounts the global `/sys/firmware/efi/efivars`. The identity service sets `PrivateMounts=yes` and mounts its own efivarfs in its namespace. `castmill-agent`, `castmill-session` and `castmill-player@` keep `InaccessiblePaths=-/sys/firmware/efi/efivars` as defence in depth. Nothing in the image needs efivars at run time (GRUB and RAUC use grubenv; the image has no fwupd, efibootmgr or bootctl), and an image test keeps it that way.

**Requests.** The service builds every message itself, in Castmill's format, with the origin taken from the provisioned Castmill URL in `castmill.conf` (the one the kiosk loads).

| Request | Answer |
|---|---|
| `info` | `pc_id`, outputs with port key and connector, `id_source`. |
| `keys{port}` | Public keys of that output and of the host, for every label this release knows, with each label's minimum release. Derived on request, so an output that appears after boot (DisplayLink, an MST branch, a monitor plugged in later) gets keys. The port must exist under `/sys/class/drm`. |
| `sign{purpose, subject, nonce, port}` | Only `register`, `login` and `upgrade`, signed with the output's key. For `register` it adds the host signature over the output kid. |
| `rotate{port or host, accept, active_kid, nonce}` | The service picks the new key from its own labels, checks the rotation gate (decision 6) and returns the new key, `sig_old` and `sig_new`, or nothing. |
| `enroll{nonce}` | The enroll message (decision 7) over a port map the service computed itself. |
| `persist` | Writes the hardware store when 1a allows it. |

**Image tests:** the EFI variable is unreadable (`ENOENT` or `EACCES`) for an unprivileged login user, a generic system service, `agent` and `player`; only root reads `/data/castmill/identity/root`; `/run` holds no private key; a monitor hot-plugged after boot can register.

### 3. Output IDs follow the physical port

The `hardware_id` suffix is a **port key**:

- **Intel:** the DDI letter from the connector's DDC/AUX adapter name (`/sys/class/drm/cardN-<conn>/ddc`), giving `DDI-B`.
- **Anything else:** the connector name, qualified with the driver on a non-primary card (`udl-DVI-I-1`). DP-MST outputs are keyed by `PATH`, best effort.

The connector name stays the display label. The agent reports port key, connector and EDID per output; Castmill flags "outputs swapped?" when a record's EDID moves to another output. Walls reference outputs by port key.

### 4. Derived values and versioned key derivation

| Value | Derivation | Secret? |
|---|---|---|
| `pc_id` | in the record, or `HMAC(K, "castmill-os/pc/v1")[:16]` | No. Keeps the `<32 hex>` host format that `os_displays.ex` and ADR-0013 rely on. |
| `hardware_id` | `pc_id + "-" + port_key` | No. |
| device name | `"castmill-os-" + hex(SHA256("castmill-os/name/v1" \| pc_id))[:8]` | No. |
| a key seed | `HKDF-SHA256(IKM=K, salt="", info=label, L=32)` | Yes. Never leaves the service. |

A key label is `castmill-os/key/v<n>|<alg>|<scope>|<port>`, where `<scope>` is `output` or `host` and `<port>` is the port key (`-` for the host). Release 1 ships `castmill-os/key/v1|Ed25519|output|<port_key>` and `castmill-os/key/v1|Ed25519|host|-`, with `ed25519.NewKeyFromSeed`. `crypto/hkdf` and `crypto/ed25519` are in the Go standard library.

Rules that keep this upgradeable:

- **A key's identity is its public key**, `kid = base64url(SHA-256(SPKI DER))`. IDs don't depend on any key, so changing the key never changes the device.
- **A new algorithm or derivation is a new label**, never a changed one: `v2`, or `|ML-DSA-65|` (Go 1.27 `crypto/mldsa`, from the 32-byte seed). Each label has a minimum release, hard-coded in the service.
- **Each component of a hybrid key gets its own label** (`castmill-os/key/v2|Ed25519+ML-DSA-65/ed|...`), never one already used for a standalone key, so the classical half can't stand in for an existing key.
- **The service keeps every derivation it ever shipped**, so it can sign with whatever key Castmill has as active.
- **Keys are made from seeds, never from a seeded random reader.** Go 1.26 ignores the `rand` argument to `GenerateKey`.
- **Pinned test vectors** (a fixed `K`, each label, the expected SPKI and a signature) run in CI under the Go version the image ships. CI fails when the Yocto recipe's Go version and CI's differ.

### 5. Login: the key is the credential, and a reinstall just logs in

The device app gets these bridge methods (bridge version bump); the agent forwards them to the service:

- `identity()` → `{pc_id, hardware_id, port_key, connector, id_source}`.
- `auth_keys()` → `[{scope, kid, alg, spki, storage: "os_root", derivation}]`.
- `auth_sign({purpose, subject, nonce})` for `register`, `login` and `upgrade` only.
- `auth_rotate({accept, active_kid, nonce})`, `auth_enroll({nonce})`, `auth_persist()` and `auth_upgrade_ready()`.

The renderer carries payloads between Castmill and the agent. It never chooses a key or the bytes that get signed, so XSS in the device app can't endorse an attacker's key.

Castmill's challenge names `active_kid` (and `pending_kid`), so the agent never guesses between derivations. The device signs on **every connect** over Castmill's single-use nonce; no timestamps, so a wrong clock doesn't matter.

**After a reinstall** the device app has no credentials. It asks for a `login` challenge with `subject = hardware_id`, signs it with the derived output key, and Castmill answers with the `device_id` and a session. Channels, schedules, tags, automations and walls are all still there. Castmill's recovery window is not used for Castmill OS reinstalls.

### 6. Bindings on Castmill, rotation and A/B safety

- **Host pinning.** A registration for `<pc_id>-<port>` carries a host-key signature. **Only claimed records and tombstones pin a host key**, never pending registrations, so an outsider who knows a `pc_id` can't squat it. A pending registration with another host key just gets its own pincode, and its claim is refused while a record or tombstone under that `pc_id` has another host key. `host_devices` counts only records with the requesting host key, which ends today's cross-organization wall freeze.
- **Tombstones.** Release and supersede keep `(hardware_id, host kid, output kid)`; a later registration must match them.
- **Rotation with continuity, started by the agent.** The service signs `rotate-old` only for a new key it holds, and `rotate-new` with that key. The new key becomes active on its first login. Host and output keys rotate the same way; the host's rotation updates its pin.
- **The rotation gate.** The service offers a new label only when the booted slot is committed and the other slot's release is at or above the label's minimum release. A fallback can therefore never land on a release that can't sign with the active key. Castmill stores each key's minimum release and refuses OS targets below the active key's. The trial-boot test matrix gets "rollback after a rotation".
- **The safety net.** A device reinstalled from installer media older than its last rotation can't derive its active key. A key retired by rotation, with storage `os_root`, may log in for a `maintain` session: it receives OS updates and reports telemetry, gets no content, and can't rotate. The owner is notified. This is refused once the device has activated a `tpm` key, and for a revoked key. After the update the device signs with its active key. Anything else goes through the owner window.

### 7. Migration: legacy devices keep their IDs and their records

On the first boot of this release with a legacy `state/machine-id` and no record, `identity init` creates `K` and takes the legacy ID as `pc_id`. Then, over the device app's existing bearer token:

1. **Enroll.** A claimed record whose `hardware_id` has this `pc_id` enrolls the PC. The enroll message (`purpose=enroll`, `extra = base64url(SHA-256(port map))`, where the port map is the sorted lines `<connector> <port_key> <output kid>`) is signed by the host key. Castmill renames that organization's records and layout outputs from `<pc_id>-<connector>` to `<pc_id>-<port_key>` in one transaction per PC and pins the host key. Until then `os_displays` accepts both suffix forms for that host.
2. **Upgrade.** Each output upgrades its own record from bearer to its derived key when Castmill's answer offers `upgrade` (Castmill's `upgrade` flow). When the key commits, Castmill clears that record's token.
3. **Persist.** The login answer carries `persist: true`, and the record is written to hardware (1a).

**Rollback safety.**

- `state/machine-id` is rewritten with `pc_id` but never moved or deleted, so an older agent reports the same host.
- **`auth_upgrade_ready` is the rotation gate for the first key:** both slots must hold a key-capable release. Devices installed fresh with a key-capable release register with a key and never have a token.
- Castmill refuses to target a release older than the active key's minimum release.

**Duplicates.** If a second PC enrolls the same legacy `pc_id` with another host key (a pre-migration clone), Castmill pins nothing new, leaves both on bearer and marks the records "needs attention: two PCs share this ID". The owner picks the PC that keeps the records. The other is told `duplicate`, switches to `pc_id = HMAC(K)` and its outputs register as new devices for the owner to claim. A clone never writes a shared ID into hardware.

The guarantee starts at migration. The dashboard shows identity coverage per device and fleet.

### 8. Real identity changes and reclaim need someone

**A real identity change** (a disk moved to another board, or both stores lost while `/data` survived) gives new keys. The device app's login with its old `device_id` is rejected, and it asks for recovery naming that `device_id`, through Castmill's owner-opened window, per PC: approval binds the new host key and every output key in one transaction, including the layout host. It is marked a conflict, and can't be bulk-approved, when the old identity connected in the last 15 minutes.

**Reclaim and resale** need someone at the device. `[identity] pair_as_new = true` is accepted only from the installer (a one-shot marker in the fresh `/data`) or from a boot-partition `castmill.conf` next to the factory-reset flag, never from `provision-usb`. The device then asks for a pincode with its same keys. Claiming it supersedes the old record: the old organization is notified at once, and the supersede takes effect after the old record has been offline for 24 hours (or at once if released). Until then the keys stay in the new registration only, and a login by those kids still resolves to the old record. The supersede moves the key rows and writes the tombstone in one transaction. **Release** deletes the record and keeps the tombstone; the device's next login fails and it asks for a pincode.

### 9. Upgrades that need no reinstall

A new derivation or algorithm (ML-DSA-65 with Go 1.27, a hybrid later) is an OTA release plus Castmill policy and a rotation. A weak algorithm is retired by policy. A new protocol version is listed in the challenge (`v` is in every message), and a new record format by the record's `v`.

**The TPM path.** A TPM key can't be Ed25519 (PC Client TPMs do P-256 and RSA-2048) and can't be derived from `K`. A later release, once Secure Boot is decided, adds the kernel TCG drivers and a TPM client in the service. The service creates a P-256 key (`ESP256`, storage `tpm`) under the owner-hierarchy primary, persists it at a fixed handle so it survives a reinstall, and introduces it by a rotation signed by the derived key. A `TPM2_Clear` or firmware TPM reset loses it, and the device then needs the owner window. Attestation can later make the `tpm` claim verifiable.

## Consequences

- **Reinstalls keep records.** A reinstall, factory reset, disk swap or NVRAM wipe on a migrated device keeps every output's record, with no action from the owner.
- **No reusable secret crosses the wire**, and Castmill stores public keys only. A leaked `hardware_id` or `pc_id` grants nothing.
- **Nothing security-relevant is fixed by the installer or by OTP.** Algorithms, derivations, the protocol version and the key's storage can change by OTA plus Castmill policy. The Pi's OTP holds only entropy in the standard layout.
- **What this does not protect against:**
  - **Someone who boots their own media, or code running as root.** They can read `K` and act as the device at any time. On a Pi, `K` can never be changed. The defences are owner-visible login events, revoke, the 24-hour supersede delay, and later Secure Boot with a TPM key.
  - **Code running as `agent`, or XSS in the device app.** It can get login signatures while it runs, but can't copy a key or endorse a foreign one. A reboot after the fix ends it.
- **What still comes back as a new device:** a board or CM5 swap; NVRAM and `/data` both lost; a port key that changes (a DDI the BIOS remaps); an MST output that is renumbered.
- **Build changes.** No new Go modules. The Pi kernel needs `NVMEM_RASPBERRYPI_OTP` and `dtparam=nvmem_priv_rw`. The global efivarfs mount goes away.

## Alternatives considered

- **A hashed bearer secret, a recovery window for reinstalls, or timestamps instead of nonces.** Replayable, an owner action per reinstall, and broken by wrong clocks.
- **One fixed algorithm, or algorithm data, an ID or a check field in OTP.** Every change would need a reinstall or be impossible on a Pi, and a non-standard layout could block Raspberry Pi's own Secure Boot tooling.
- **Derived private keys in `/run` for the agent,** or a per-PC output secret handed to the agent. Simpler, but code running as `agent` could copy every key this release knows, including those for future rotations.
- **Masking the efivars mount unit.** It doesn't stop PID 1 mounting efivarfs.
- **A retired key that may rotate.** A leaked retired key could then rotate the device to an attacker's key; it gets only a `maintain` session.
- **An automatic switch to a new `pc_id` on a duplicate.** Anyone who knows a `pc_id` could trigger it; the owner decides.
- **A TPM root in 1.0.** Without Secure Boot root can still use it. It arrives later by rotation.
- **`pair_as_new` from a runtime USB stick**, or a veto for the old organization on supersede. The first makes a takeover a one-minute job; the second lets a hijacker block the owner.

## Implementation plan

Each step ships on its own. An older Castmill keeps working with the new agent, because hardware writes, key upgrades and rotations wait for Castmill's answers.

1. **`fix(os)`:** `castmill-data-setup` keeps `identity/`; `castmill-efivars-off.service`; `InaccessiblePaths` on the agent, session and player units; image tests from decision 2.
2. **`feat(agent)`:** `agent/internal/identity` (EFI with the immutable flag, OTP, fingerprint, ports, `derive.go` with labels, minimum releases and pinned vectors), `castmill-identity.service` and its socket, `id_source` and per-output port and EDID in `hardware_info`, `[identity] pi_otp` and `pair_as_new`. CI runs the vectors under the image's Go version. `hardware_id` doesn't change yet.
3. **`feat(agent,player)`:** the bridge methods of decision 5 with a bridge version bump, the rotation gate, `auth_upgrade_ready`. The agent switches to port keys only after Castmill confirms the enrollment. This can ship before Castmill's server PR: the device app uses the methods only when the server and the bridge both support them. Add "rollback after the identity switch" and "rollback after a rotation" to the trial-boot test matrix.
4. **`docs`:** ADR-0013, `factory-reset.md`, `pairing.md`, `castmill-integration.md`, the affected specs and `implementation-status.md`. Pending hardware tests: the EFI variable across a BIOS/ME flash and a rewrite after reboot; DDI names before and after a BIOS update; the OTP row count, a write and read-back, and `rpi-fw-crypto` HMAC on a spare Pi 5.
5. **Later, each an OTA release:** `go.mod` to 1.27 and an ML-DSA-65 label; the TPM key.

## Open questions for the product owner

1. **Pi OTP:** `auto`, gated by Castmill's `otp_allowed` and off until the spare-Pi test passes, or only when provisioning opts in?
2. **x86 root:** the EFI variable on every PC for 1.0, with the TPM key added later by rotation?
3. **The `maintain` safety net** for a retired `os_root` key (decision 6): accept it, or send those devices to the owner window too?
4. **Reclaim:** `pair_as_new` only from the installer or the factory-reset flow, with a 24-hour supersede delay? Should the superseded organization keep the orphaned record?
5. **"Replace hardware"** (move a record to a new board): needed for 1.0, and in bulk for a site?
