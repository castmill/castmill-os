# 04 — Security

Status: the security design for 1.0 · Related: SEC-* · Items marked *planned* or "Not implemented yet" are not built ([implementation status](../implementation-status.md)).

## Threat model (summary)

| Threat | Examples | Main mitigations |
|---|---|---|
| Remote attack on the device | Exposed services, browser exploits through content | No inbound ports, sandboxed player, fast Chromium/Electron updates |
| Malicious or tampered update | Compromised mirror or CDN | Signed bundles, key pinning, verified boot |
| Physical access | Stolen device, USB boot, SD card swap | Secure Boot, dm-verity, encrypted `data`, keys in the TPM, boot-order lock |
| Persistence after compromise | Modified system binaries | Read-only verified rootfs; reboot returns to a known state |
| Impersonating a device or the server | Fake player, man-in-the-middle | Castmill device token per screen ([ADR-0008](../adr/0008-reuse-castmill-device-stack.md)); TLS to the backend; pinned backend CA |
| Supply chain | Vulnerable upstream components | SBOM, CVE scanning, pinned and reproducible builds |

> **Not implemented yet:** verified boot (Secure Boot, Pi signed boot), dm-verity, encryption of `data`, keys in the TPM, a boot-order lock, a pinned backend CA (the device uses the system's root certificates) and reproducible builds. Built: no inbound ports, the sandboxed player, signed bundles, the SBOM and CVE report, pinned layer versions. See the [implementation status](../implementation-status.md).

## Chain of trust

**Today:** firmware → GRUB (UEFI) or the Pi firmware → kernel → read-only ext4 rootfs. Updates are verified by RAUC (signed verity bundles, see below); boot itself isn't verified, and nothing checks the integrity of the system once it is on disk. *Planned* (see the [roadmap](11-roadmap.md)):

- **x86-64:** UEFI Secure Boot → systemd-boot → signed UKI (kernel + initramfs + cmdline with the dm-verity root hash) → dm-verity rootfs. Ship our own Secure Boot keys, with a documented enrollment process for mini PCs (and a shim-based option where custom key enrollment isn't practical).
- **Raspberry Pi 5 / CM5:** Raspberry Pi signed boot (customer key in OTP) → signed boot image → dm-verity rootfs. Enabling it is **optional and irreversible** per device; document it for customers who need it.
- **Runtime:** dm-verity checks every block read from the rootfs; corruption or tampering is detected and leads to a reboot or rollback.

dm-verity is decided in [ADR-0011](../adr/0011-dm-verity.md): the kernel sets it up itself, without an initramfs. On `main` are the agent's verity helper, the boot-loop guard and the kernel option; the verity images, the boot setup (GRUB, tryboot) and mounting the system through dm-verity are not built. Secure Boot and the signed boot chain above are not decided yet.

## Network exposure

- nftables policy: **drop all inbound** except established and related connections. No SSH daemon in production images.
- Outbound only, and only what a player needs: the web (TCP 80 and 443, UDP 443), DNS, NTP and DHCP. Everything else is refused, and so is the local network except DNS, NTP and DHCP. A configured proxy's port is allowed everywhere ([network requirements](../operate/network.md)).
- The outbound rules are in releases since 0.6.0; earlier releases filter inbound only. They are not verified as a built image on real hardware, and neither are IPv6 or a proxy.
- Optional allowlist of hosts for locked-down customer networks: not yet. The firewall can't filter by name; the player will, with a list from Castmill.
- HTTP(S) proxy support, including a custom CA. The proxy from `castmill.conf` is used by the agent and the player. RAUC gets the proxy settings too, in releases after 0.6.0. *Not implemented yet:* the proxy's CA certificate is stored but not used.

## Identity and secrets

Devices use Castmill's own device identity ([ADR-0008](../adr/0008-reuse-castmill-device-stack.md)):

- Each screen pairs with a pincode in Castmill's device app and receives a **device token**, stored in that output's kiosk-shell profile on `data` (readable only by the `player` user).
- The agent keeps a random **device ID** on `data`; a screen's hardware ID is the device ID plus its output name. A factory reset creates a new device ID, so screens must be paired again.
- Removing a device in Castmill invalidates its token.
- *Planned:* bind the device token to a TPM-held key where a TPM is present (a Castmill platform feature). The original per-device certificate and mutual-TLS design was replaced by ADR-0008.

## Data at rest

> **Not implemented yet:** `data` is plain ext4. The Castmill credentials, the Wi-Fi password and the applied `castmill.conf` are readable by anyone who takes the disk out. Encryption is to decide before 1.0 ([roadmap](11-roadmap.md)).

- **x86-64 with TPM 2.0:** `data` is LUKS2, with the key sealed to the TPM (bound to PCRs for Secure Boot state).
- **Raspberry Pi:** no TPM. Options are under evaluation (key derived from an OTP secret, or no encryption). See [open questions](01-vision-and-requirements.md#open-questions).

## Least privilege

- `player` user: owns the compositor session and Electron; no capabilities; can only write to the player cache.
- `agent` user: talks to RAUC and logind over D-Bus via polkit rules; may trigger reboots and restart the display session, the players and RAUC (not stop them); no general root shell.
- Proxy settings from `castmill.conf` reach services, root ones included, only as a checked copy: the proxy variables alone, each value made of the characters a proxy address or a `no_proxy` list can contain. `castmill.conf` with anything else in a proxy value is rejected.
- systemd hardening on all services: `ProtectSystem=strict`, `ProtectHome`, `NoNewPrivileges`, `PrivateTmp`, `RestrictAddressFamilies`, `SystemCallFilter`, `CapabilityBoundingSet`. *Today* only the agent has the full set; the players and the health check have a partial set (no system call filter), and the display session and the root helpers (provisioning, firewall, outputs, `data` setup) have none.
- Electron: `contextIsolation: true`, `sandbox: true`, no Node.js in content renderers, a strict IPC surface in a preload script, and navigation limited to Castmill origins plus allowed content origins. The kiosk shell reads a list of allowed origins from its configuration, but nothing sets it yet.
- An AppArmor or SELinux profile for the player MAY follow after v1.

## Vulnerability management

- SPDX SBOM generation in every build. Each release publishes the SBOM and a CVE report per image (OE-core's `sbom-cve-check` on the SBOM, against the CVE databases of the release day).
- **Electron/Chromium** is the largest and most exposed component. Track Electron stable releases and ship security releases promptly (NFR-006). CI checks that hardware video decoding still works on every Electron upgrade.
- Kernel: LTS series with regular point-release updates.
- Public security advisory process and `SECURITY.md` with a disclosure contact. *Planned:* the repository has no `SECURITY.md` yet.
- Prepare for EU **Cyber Resilience Act** obligations: SBOM, vulnerability handling, security updates for the support period, and incident reporting.

> **Not implemented yet:** the CI check of hardware video decoding, a re-scan of CVEs after the release day, Electron/Chromium in the CVE report (the recipe names no CVE product), and a signal when Electron publishes a fix. No release is marked as a security release yet.

## Development vs production

- Development images (SSH, root login) are visibly marked on screen ("DEVELOPMENT IMAGE") and trust only the development key. Exception: the `vm-arm64` image of a release is a development image built with the production keyring, so the VM can test production updates.
- Release images trust only the production root CA; release bundles are re-signed with the production key in a protected, approval-gated job. Production devices reject development bundles and the other way round. See [Release signing](../release-signing.md).
