# 10 — Build, release and testing

Status: the build, release and test plan for 1.0; the notes say what is built today ([implementation status](../implementation-status.md)) · Related: [ADR-0006](../adr/0006-github-actions-ci.md)

The repository is hosted on **GitHub** (Enterprise Cloud organization). **GitHub Actions** automates testing, validation, building and releasing every version. All builds run on GitHub-hosted runners.

## Build

- Yocto 6.0 "Wrynose" LTS, configured with **kas**: `kas/x86-64.yml`, `kas/rpi5.yml`, `kas/vm-arm64.yml` (development VM), plus the `kas/dev.yml` overlay. The same kas files are used locally and in CI. Builds run in the official kas container (`kas-container`), so the host needs only Docker.
- The **shared state (sstate) cache** is kept in the **GitHub Actions cache**, one entry per target (about 7 GB each). The repository's cache limit is raised to 25 GB (paid per GB above the free 10 GB) to keep all of them; at 10 GB, saving one target's cache evicted the others, and those targets built from scratch. Builds also use the **Yocto Project's public sstate mirror** (over HTTPS, with its hash-equivalence server) for what the project has already built, mostly toolchains and native tools. With its cache, a target builds in 10 to 30 minutes; without any cache, 3 to 5 hours, close to the CI time limit.
- Reproducible builds enabled; build outputs are content-addressed.
- Build outputs per target: disk image + bmap, RAUC bundle, installer (x86), SBOM (SPDX), CVE report, license manifest, source archive of GPL/LGPL packages (Yocto `archiver` class).
- Production builds set `INCOMPATIBLE_LICENSE` to exclude GPL-3.0/LGPL-3.0/AGPL-3.0 packages (ADR-0007); development images may include them.

> **Not implemented yet:** reproducible builds (the image records its build time, so two builds of the same commit differ), the license manifest and the GPL/LGPL source archive in the build outputs, and `INCOMPATIBLE_LICENSE`: it is not set, so nothing keeps GPLv3 packages out of the images (LIC-002, LIC-003). Built today per target: disk image + bmap, RAUC bundle, installer (x86-64) and SPDX SBOM; `release.yml` adds the CVE report.

## Versioning

- OS version: [Semantic Versioning 2.0.0](https://semver.org/) `MAJOR.MINOR.PATCH`, starting at `0.1.0`. Git tags `vX.Y.Z`, created by the automatic release (earlier release candidates were `vX.Y.Z-rc.N`).
  - **MAJOR:** breaking changes for devices or integrators, for example an incompatible device API, a disk layout change that needs a reinstall, a `castmill.conf` format change, or dropping supported hardware.
  - **MINOR:** new features, new hardware support, Electron/Chromium feature upgrades.
  - **PATCH:** bug fixes and security fixes only.
  - While the version is `0.y.z`, breaking changes bump MINOR. `1.0.0` is the v1.0 release from the roadmap.
- The next version follows from the [Conventional Commits](https://www.conventionalcommits.org/) since the last tag (`scripts/next-version.sh`): `feat` → MINOR; `fix`, `perf`, `build`, `revert` → PATCH; `!` or a `BREAKING CHANGE:` footer → MAJOR; a `Release-As: X.Y.Z` footer sets it. Commits that don't change the images (`docs`, `ci`, `test`, `chore`) release nothing (see [CONTRIBUTING.md](../../CONTRIBUTING.md#versioning)).
- Untagged builds get a pre-release version from `scripts/version.sh`, for example `0.1.1-dev.5.g1a2b3c4` (5 commits after `v0.1.0`). Pre-release identifiers instead of `+build` metadata keep the version valid in `os-release`.
- The image manifest records the Electron, player, kernel and Mesa versions. Components in this repository (`castmill-agent`, the kiosk shell) carry their own SemVer versions.
- Branches: `main` (development) and `release/X.Y` (maintenance for security and patch releases of `X.Y`). *Today* there are no maintenance branches: releases are made from `main` only.

## CI/CD on GitHub Actions

### Runner strategy

Everything runs on **GitHub-hosted runners** (decided, see ADR-0006). Standard runners (4 CPUs, 16 GB RAM, 14 GB SSD) are too small for Yocto, so builds use **larger runners**, which our GitHub Enterprise Cloud organization can provision (Ubuntu x64, 16–64 cores, 600–2040 GB SSD). Every GitHub-hosted job, larger runners included, is limited to 6 hours. *Today* builds run on standard runners until the larger runners are set up (see `build.yml` below).

| Runner | Used for | Trust |
|---|---|---|
| **Standard GitHub-hosted** (`ubuntu-latest`) | Lint, docs, unit tests, workflow security checks | Any PR, including forks |
| **Larger runners** (group `castmill-os-builders`, label `castmill-os-builder`; 32-core to start) | Yocto builds, QEMU boot tests | Trusted code only (see below) |
| **Larger runner with a static IP** | Driving the hardware lab (see below; *planned*) | Trusted artifacts only |
| **Signing** (GitHub-hosted job in a protected environment) | Signing release artifacts through an external HSM/KMS (*today* the production signing key is a secret of the protected environment) | Releases from `main` only, manual approval |

Larger runners are billed per minute, also for public repositories. A **custom runner image** (Enterprise feature) can pre-install build dependencies later if the container start-up becomes a noticeable cost.

**Hardware lab** (*planned*; it doesn't exist yet, and hardware is tested by hand): physical devices can't run inside GitHub, but the CI jobs can still. The lab exposes only a test controller (for example a labgrid coordinator controlling power, serial consoles, HDMI capture and network switches). A larger runner with a **static IP address** (Enterprise feature) connects to it over mutual TLS, and the lab firewall only accepts those IPs. Nothing executes jobs inside the lab network, and no self-hosted runners are needed.

### Public-repository safety rules

The repository is public and open to outside contributions, so untrusted code must never reach paid build runners unreviewed, the hardware lab, signing keys or the shared cache:

1. Fork PRs run **only** on standard GitHub-hosted runners, with no secrets. The repo setting "Require approval for workflow runs from fork pull requests" is set to all outside contributors.
2. Yocto builds and lab tests run only for releases (`release.yml`, on pushes to `main`), on schedules, and when a maintainer starts them (`workflow_dispatch`). A fork PR's commit is built only after code review. This also keeps paid larger-runner minutes under maintainer control.
3. **Only trusted builds (pushes to main and release branches) write to the build cache**; other builds restore it read-only, to prevent cache poisoning.
4. The lab controller accepts connections only from the static IPs of our larger runners, with mutual TLS; lab credentials are environment secrets available only to trusted workflows.
5. All third-party actions are **pinned to a commit SHA**. Workflows get minimal `permissions:`. Workflow files are linted (`actionlint`) and security-scanned (`zizmor`).
6. Cloud access uses **OIDC** short-lived credentials; no static cloud keys stored in GitHub secrets.
7. `CODEOWNERS` requires maintainer review for `.github/`, `kas/`, `layers/`, the keyrings and the signing configuration. Branch rulesets on `main` and `release/*` require the CI checks to pass and signed commits.

### Workflows

| Workflow | Trigger | Runner | What it does |
|---|---|---|---|
| `checks.yml` ✅ | every PR, push | standard | Markdown link check, `actionlint`, `zizmor`, yamllint, shellcheck, kas config resolution; agent checks (`gofmt`, `go vet`, `go test -race`, the dm-verity test, cross-builds, Go module pins against the Yocto recipe) and the player tests; Conventional Commits + DCO sign-off on PR commits (`scripts/check-commits.sh`); to add: `reuse lint` |
| `build.yml` ✅ | called by `release.yml`, manual (a branch, or a reviewed fork PR's SHA). Not on every push or PR: a build takes hours, and `checks.yml` guards every change | larger runners (standard for now) | kas build per target (`x86-64`, `rpi5`, `vm-arm64` dev image); images, RAUC bundles + SBOM uploaded as workflow artifacts. Runs on standard runners (x86-64 and arm64) until the larger runners exist (repository variable `CASTMILL_LARGER_RUNNERS=true`); a cold build may need two runs, since the shared-state cache is saved even when a run hits the time limit. Only builds of `main` (releases and manual runs) save the cache (GitHub scopes caches by ref; every ref can restore `main`'s). |
| `qemu-test.yml` (*planned*) | after `build.yml` | larger runners (KVM) | Boot the x86-64 image in QEMU: health check, A/B update, forced rollback, power-cut simulation |
| `nightly.yml` (*planned*) | schedule (daily) | larger runners (static IP for the lab) | Full build from `main` → `nightly` channel → hardware lab suites |
| `release.yml` ✅ (initial) | every push to `main`; releases only when the commits call for a new version (`scripts/next-version.sh`). Maintenance branches (`release/X.Y`) need their own version lines first, so two branches never pick the same tag | larger runners → standard | Builds all targets with images that trust only the production root CA, re-signs the bundles with the production key in the protected `sign` job, writes a CVE report per image (`scripts/cve-report.sh`), and publishes a GitHub release with its tag `vX.Y.Z` (a pre-release until 1.0; images, bundles, `manifest.json`, SBOMs, CVE reports, `SHA256SUMS`). Test gates and attestations come before v1.0. |
| `cve-watch.yml` (*planned*) | schedule (daily) | GitHub-hosted | Compares the latest release's SBOM against new CVEs; opens an issue if critical |
| `bump-deps.yml` (*planned*) | schedule (weekly) | GitHub-hosted | Opens PRs for new Yocto layer revisions and Electron releases (Dependabot handles action versions; that part is in place) |

### Release pipeline (`release.yml`)

```
push to main ─► next version from the commits (none → stop)
   │
   ├─ 1. Build (or promote the exact artifacts already tested in nightly/RC, by content hash)
   ├─ 2. QEMU tests + hardware lab suites (required for release)
   ├─ 3. Sign ──► protected environment "production-signing"
   │             · required reviewers (2 maintainers)
   │             · keys in HSM/cloud KMS, accessed via OIDC; RAUC and Secure Boot signing over PKCS#11
   ├─ 4. Attest  ──► build provenance (actions/attest-build-provenance) for every artifact
   ├─ 5. Publish
   │     · GitHub Release: images (.wic.zst + .bmap), x86 installer, SBOM, CVE report,
   │       license manifest, SHA256SUMS (signed), release notes
   │     · GPL/LGPL source archives (object storage, linked from the release)
   │     · RAUC bundles → object storage / CDN
   │     · Register the release manifest in the Castmill backend (channel: canary for -rc, beta for final)
   │     · Update the Raspberry Pi Imager repository JSON (final releases only)
   └─ 6. Promotion to stable happens in Castmill's rollout engine, not in CI
```

> **Built today:** steps 1, 3 and part of 5. `release.yml` builds every target, waits for a maintainer to approve the `sign` job, re-signs the bundles with the production key and publishes a GitHub release (a pre-release until 1.0) with the images, the x86-64 installer, the RAUC bundles, `manifest.json`, SBOMs, CVE reports and `SHA256SUMS` (not signed). Castmill imports the release manifest from GitHub every hour. *Not implemented yet:* the QEMU and lab test gates (step 2), build provenance (step 4), the license manifest and GPL/LGPL source archives, object storage for bundles, channels and the Raspberry Pi Imager entry.

- Each file in a GitHub Release must be **under 2 GiB**. Compressed images are well below that; CI checks artifact sizes before uploading.
- RAUC bundles are served from object storage/CDN, not GitHub Releases, because devices need fast range requests and Castmill controls the rollout. *Today* devices stream the bundles from the GitHub release ([03](03-updates.md#artifacts)).

## Release channels and cadence

| Channel | Audience | Source | Cadence |
|---|---|---|---|
| `nightly` | CI and hardware lab only | `main` | Daily |
| `canary` | Internal devices | `-rc` tags | Weekly |
| `beta` | Opt-in customers | Final tags | Every 2–4 weeks |
| `stable` | Everyone | Promoted from `beta` in Castmill | Monthly feature releases + security releases as needed |

> **Not implemented yet:** channels and a fixed cadence. Every release from `main` that the commits call for is published as a GitHub pre-release until 1.0, and an organization in Castmill chooses its version by policy ([03](03-updates.md#choosing-the-version-today)).

Security releases (`PATCH` bumps from `release/*`) can go straight to `stable` with a fast staged rollout, after the automated QEMU and lab tests pass.

## Signing

- The production root CA is offline (its encrypted key in two maintainers' password managers). Its signing key is in the protected `production-signing` environment and only the `sign` job of `release.yml` reads it, after a maintainer's approval; that job runs no build code. Later: the signing key in an HSM/KMS through OIDC. See [Release signing](../release-signing.md).
- Development keys (also kept outside the repo) sign pushes, pull requests and dev images. Production devices reject them.
- Key rotation: devices trust the root CA, so a new signing key needs no device update (see [03](03-updates.md)).

## Testing

### Developer testing

Before anything ships, developers run images locally: the `vm-arm64` development VM on Apple Silicon Macs (QEMU with HVF acceleration) for functional tests, and real devices on the desk for media and performance. See [docs/development.md](../development.md).

### Per pull request

- `checks.yml` (all PRs): fast checks only, minutes at most. Image builds (`build.yml`) and later `qemu-test.yml` run for releases, or when a maintainer starts them for a change that needs an image to test.

### Hardware-in-the-loop lab (nightly and every release candidate)

Devices: every tier-1 model, connected to controllable power (smart PDU/relays), serial console, HDMI capture (to check that frames are rendered), and a network switch that can cut links. **labgrid** is the candidate for controlling power, serial and boot. CI jobs on GitHub-hosted larger runners (static IP) reserve devices through the lab controller, flash the image under test and run the suites remotely.

Test suites:

- **Boot & health:** cold boot to first frame time (NFR-003).
- **Media:** fixed playlist of reference videos per content profile; measure decoder name, CPU, dropped frames, A/V sync.
- **Update:** install from N-1 and N-2; power cut at random points during install; forced health failure → rollback.
- **Power-cut torture:** 100+ random power cuts across boot, playback and update.
- **Network chaos:** link down, DNS failure, NTP blocked, captive portal, proxy.
- **Display:** hotplug, rotation changes, mode changes, CEC power cycle.

Results are uploaded as workflow artifacts and summarized in the job summary. A failing lab suite blocks the release.

None of these suites runs yet. Hardware is tested by hand, on one Intel mini PC ([09](09-hardware-support.md)); an update, a rollback and power cuts are not tested on hardware.

### Soak

- Every release candidate runs **30 days** on a lab group, plus the `canary` field fleet, before being promoted to `stable` (NFR-005). Security releases use a shortened soak.
- *Not done yet* for any release.

## Open questions

- Whether to build Electron from source or package the official prebuilt binaries (has a big impact on build time). Today the image uses the prebuilt binaries (`electron-bin`).
- Where the hardware lab lives, and who maintains it.
