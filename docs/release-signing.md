# Release signing

Every Castmill OS update bundle is signed, and a device only installs bundles whose signature it trusts. Releases are signed with the **production** key; on-demand builds (*Run workflow* on `build.yml`, development images included) with the **development** key. A release image doesn't accept development bundles, and an image from an on-demand build doesn't accept release bundles.

## How it fits together

| Key | What it is | Where it lives |
|---|---|---|
| **Root CA** | Approves signing keys. Its public certificate is in every release image, so devices trust whatever it approved. | The encrypted key file and its passphrase in the password managers of two maintainers. Never on a server or in CI. |
| **Root certificate** | The public half of the root CA. | `layers/meta-castmill/files/keys/production-keyring.pem` in this repository |
| **Signing key** | Signs the bundles of each release. Valid for 2 years. | GitHub secrets `CASTMILL_PROD_RAUC_KEY` and `CASTMILL_PROD_RAUC_CERT` in the protected **production-signing** environment |

Releases are automatic: `release.yml` runs on every push to `main`. If the commits since the last release call for one (`scripts/next-version.sh`, see [CONTRIBUTING.md](../CONTRIBUTING.md#versioning)), it releases the next version:

1. **version** works out the next version. With only docs, CI, tests or chores since the last release it is empty and the run ends here.
2. **build** builds all targets (`build.yml` with `production-keyring: true`). Every image trusts only the root certificate; bundles are signed with the development key at this point. This includes the `vm-arm64` image: it is a development image (root login, SSH) in every build, and in a release it carries the production keyring and gets a production-signed bundle like the others.
3. **sign** waits for a maintainer's approval. It first checks that the root file system in every bundle, which is the one in the images, has exactly the production keyring as `/usr/lib/rauc/keyring.pem`; the release fails otherwise. It then re-signs every bundle with the production key (`rauc resign`, which checks the development signature first) and checks the result against the root certificate. It's the only job that can read the production signing key, and it runs no build code.
4. **cve-report** scans each image's SBOM while **sign** waits. Open CVEs are reported with the release; they don't block it.
5. **publish** creates the GitHub release and its tag `vX.Y.Z` with the images, the x86-64 installer, the production-signed bundles, the SBOMs and CVE reports, `manifest.json` (the bundle URL, SHA-256 and size per hardware family, which Castmill imports to offer the version) and `SHA256SUMS`. Every `v0.x` release is marked as a pre-release.

Nobody tags by hand. Until a maintainer approves **sign**, the release waits; merges in the meantime are released together by the next run. To skip a release, reject the approval.

What the pipeline doesn't do: no job boots an image or installs a bundle before it is signed and published, and only the bundles are signed (`SHA256SUMS` and the other files are not). Automated tests in QEMU and signatures for all release files are planned before 1.0 ([roadmap](specs/11-roadmap.md)).

## One-time setup

You need `openssl` and the GitHub CLI (`gh`) on your own computer.

1. **Create the GitHub environment.** In the repository's *Settings → Environments*, create `production-signing`. Add yourself (and your partner) as **required reviewers**, and limit its deployment branches to `main`.
2. **Create the keys:**

   ```sh
   scripts/gen-prod-keys.sh new ~/castmill-keys
   ```

   It prints a passphrase once. Copy it right away.
3. **Store the root CA** in your password manager: the file `root-ca.key.enc.pem` and the passphrase. Give your partner the same two things for their password manager. Two copies in two places mean losing one is no problem, and the file is useless without the passphrase.
4. **Commit the root certificate** (it's public):

   ```sh
   cp ~/castmill-keys/root-ca.pem layers/meta-castmill/files/keys/production-keyring.pem
   git add layers/meta-castmill/files/keys/production-keyring.pem
   git commit -s -m "feat: production keyring"
   ```

5. **Upload the signing key** to the environment:

   ```sh
   gh secret set CASTMILL_PROD_RAUC_KEY  --env production-signing < ~/castmill-keys/signing.key.pem
   gh secret set CASTMILL_PROD_RAUC_CERT --env production-signing < ~/castmill-keys/signing.cert.pem
   ```

6. **Delete** `~/castmill-keys` from your computer.
7. **Development keys for CI**, if the repository doesn't have them yet. Every build signs its bundles with them, and **sign** needs their keyring to check the development signature: without them each build makes throw-away keys and **sign** fails.

   ```sh
   scripts/gen-dev-keys.sh ~/castmill-dev-keys
   gh secret set CASTMILL_DEV_RAUC_KEY     < ~/castmill-dev-keys/rauc-signing.key.pem
   gh secret set CASTMILL_DEV_RAUC_CERT    < ~/castmill-dev-keys/rauc-signing.cert.pem
   gh secret set CASTMILL_DEV_RAUC_KEYRING < ~/castmill-dev-keys/rauc-keyring.pem
   ```

From the next release on, approve the **sign** job when GitHub asks (the release's workflow run shows *Review deployments*).

::: warning Devices that trust the development key
These devices trust the development key and reject every production-signed update:

- devices installed from the release images of **v0.3.0-rc.2 to v0.4.0**, which carry the development keyring;
- devices installed from older images or from on-demand builds (development images included).

Install them once from release **0.5.0 or later**. The check in the **sign** job keeps a release with another keyring from being published.
:::

## Renewing the signing key

The signing certificate is valid for 2 years. Renew it before it expires. A bundle signed with an expired certificate fails the **sign** job's check, and devices reject it: they check the certificate at the time the bundle was signed (`use-bundle-signing-time` in RAUC's `system.conf`). To renew it:

1. Restore `root-ca.key.enc.pem` and `root-ca.pem` from the password manager into an empty directory, for example `~/castmill-keys`.
2. Run `scripts/gen-prod-keys.sh renew ~/castmill-keys` and type the passphrase.
3. Upload the new `signing.key.pem` and `signing.cert.pem` with the two `gh secret set` commands above.
4. Delete the directory.

Devices need no update: they trust the root CA, not a particular signing key.

## If something goes wrong

| What happened | What to do |
|---|---|
| A maintainer's password manager is lost | Nothing urgent: the other copy works. Make a new second copy. |
| Both copies of the root CA are lost | No new signing keys can be issued once the current one expires. Create a new root CA, ship it in a release signed with the current signing key (devices then trust both), and move to the new one. |
| The signing key leaked (for example a compromised GitHub account) | Delete the GitHub secrets, issue a new signing key with `renew`, and plan to remove trust in the old key: a release whose keyring adds a certificate revocation list for the leaked certificate. Devices don't check revocation lists today (RAUC's `check-crl` isn't set in `system.conf`), and this procedure hasn't been tried; testing it once is planned before 1.0 ([roadmap](specs/11-roadmap.md)). |
| The root CA key leaked | Treat every device as untrusted for updates: create a new root CA and re-flash devices. Keep the passphrase and the file separate from anything else to make this unlikely. |
