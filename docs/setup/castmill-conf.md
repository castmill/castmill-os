# castmill.conf

`castmill.conf` configures a device without a keyboard: Wi-Fi, proxy, time servers and time zone. It is the only place to set the time zone. It's a [TOML](https://toml.io) file that you put on the device's **boot** partition before it boots.

## How it's applied

**On the boot partition:**

1. Put `castmill.conf` in the root of the **boot** partition (the FAT partition your computer shows after flashing).
2. At boot, `castmill-provision` applies it before the network and the agent start.
3. The file is then moved to `/data` and **deleted from the boot partition**, so Wi-Fi passwords don't stay there in plain text.

It works on every boot, not just the first: to change the Wi-Fi of a device in the field, put a new `castmill.conf` on its boot partition and reboot.

**On a USB stick:** plug a FAT or exFAT stick with `castmill.conf` in its root into the device. It's applied right away, **only while the device is offline**, and the file stays on the stick for the next device. Wi-Fi takes effect at once; proxy and NTP settings after the next reboot. See [Wi-Fi on site](./wifi.md), which also explains the on-screen setup.

::: warning Typos stop the file
Unknown keys are rejected so a typo can't leave a device silently unconfigured. If the file has an error, nothing in it is applied, it stays on the boot partition so you can fix it, and the error is logged by `castmill-provision`. Nothing on the screen says so: a release image has no console to read the log on, so a device that stays offline with the file still on its boot partition has an error in the file.
:::

## Example

```toml
[network]
wifi_country = "ES"                # optional: the time zone's country by default

[network.wifi]
ssid = "Store-Signage"
psk = "your-wifi-password"

[network.proxy]
https = "http://proxy.example.com:3128"
no_proxy = "localhost,127.0.0.1,.example.com"

[time]
ntp = ["ntp1.example.com", "ntp2.example.com"]
timezone = "Europe/Madrid"
```

## Reference

### Wi-Fi

Section `[network.wifi]`.

| Key | Type | Description |
|---|---|---|
| `ssid` | string, required | Network name |
| `psk` | string | WPA/WPA2 passphrase. Leave it out for open networks. |
| `hidden` | boolean | `true` if the network doesn't broadcast its name |

The device creates a NetworkManager connection that's tried automatically. Ethernet keeps working and needs no configuration.

Supported are open networks and networks with a passphrase (WPA/WPA2-Personal), with addresses from DHCP. There are no keys for WPA-Enterprise (802.1X), for WPA3-only networks, or for a fixed IP address, DNS server or gateway, on Wi-Fi or Ethernet.

#### Wi-Fi country

Key `wifi_country` in section `[network]`: the two-letter code (ISO 3166) of the country the device is in, like `"SE"` or `"ES"`. A code that isn't a country is rejected, like other mistakes in the file. Wi-Fi channels and power limits differ by country. Without one, Wi-Fi follows the strictest worldwide rules, and networks on some channels (for example 2.4 GHz channels 12 and 13, common in Europe) show up late or not at all.

You rarely need it: by default the device uses the country of its time zone (from `[time]`, aliases like `US/Eastern` included), applied at the next boot. A time zone without a country, like `UTC`, gives the worldwide rules. Set it when the time zone doesn't match the country, or when the device should get it right before its first connection.

### Proxy

Section `[network.proxy]`.

| Key | Type | Description |
|---|---|---|
| `http` | URL | Proxy for `http://` |
| `https` | URL | Proxy for `https://`, which is what Castmill uses |
| `no_proxy` | string | Comma-separated hosts and domains that bypass the proxy |
| `ca_cert_file` | path | PEM certificate of a TLS-inspecting proxy, relative to `castmill.conf`. Accepted and stored, but nothing uses it yet. |

Proxy addresses may contain letters, digits and `. _ ~ : / @ % + [ ] -`; `no_proxy` also `, *`. A value with anything else (spaces, quotes, line breaks) makes the whole file invalid, so a typo can't leave the device without its proxy unnoticed in the log.

The agent, the players and, in releases after 0.6.0, OS updates use the proxy. The [firewall](../operate/network.md#proxies) lets the proxy's port through.

::: warning Known limitations
- **Up to 0.6.0, OS updates don't go through the proxy.** The updater downloads the bundle directly, so a device whose only way out is the proxy pairs and plays but can't install updates.
- **TLS-inspecting proxies don't work.** The certificate in `ca_cert_file` isn't given to the agent or the players, so they refuse the proxy's certificates.
- **Proxies that ask for a user name and password aren't supported** by the players.
- **No real proxy has been tested,** only a simple one in the virtual machine.

The proxy's certificate is on the [roadmap](../specs/11-roadmap.md).
:::

### Time

Section `[time]`.

| Key | Type | Description |
|---|---|---|
| `ntp` | list of strings | NTP servers to use instead of the defaults |
| `timezone` | string | IANA time zone, such as `Europe/Madrid` or `America/New_York`. Used for schedules and the maintenance window. |

**Set the time zone on every device.** Without it the device runs on UTC: the [device schedule](../operate/device-schedule.md) switches screens at UTC hours, and the device restarts for [updates](../operate/updates.md) between 03:00 and 05:00 UTC, which is daytime in much of the world. `castmill.conf` is the only way to set it; the Castmill dashboard has no setting for it. On a device that is online a USB stick is ignored, so the file has to go on the boot partition.

When NTP is blocked, the device sets its clock from the `Date` header of Castmill's HTTPS responses.

### Identity

Section `[identity]`, for the device identity ([ADR-0016](../adr/0016-persistent-device-identity.md)).

| Key | Type | Description |
|---|---|---|
| `pi_otp` | `"auto"` or `"off"` | Raspberry Pi 5 and CM5: `"auto"` (default) lets the device keep its identity in the OTP memory of its private key, once Castmill allows it; `"off"` never reads or writes that memory, for devices whose integrator uses it. Development images never use it. Ignored on other hardware. From a USB stick too, it applies to the next read or write of that memory without a reboot. Kept until a later file sets it again. If the saved provisioning file cannot be read or parsed, OTP stays off until it can be read again; a missing file uses the default. |
| `pair_as_new` | boolean | Pair the device as a new one, for example after selling it. Honoured only from the boot partition, in the first boot after an installation or after a factory reset requested on the boot partition; anywhere else (a USB stick, a later boot) it is ignored with a warning in the log. Has no effect yet |

No release writes the identity to hardware yet: that waits for support in Castmill.

::: warning Older releases reject this section
Releases before 0.8.0 don't know `[identity]` and reject the whole file as a typo. Leave the section out of files for devices that may still run them.
:::

### Backend (development images only)

Section `[backend]`.

| Key | Type | Description |
|---|---|---|
| `url` | URL | Castmill server to use instead of `https://castmill.net` |
| `ca_cert_file` | path | PEM certificate of a private CA for that server |

Production images ignore this section and log a warning.

### Enrollment (reserved)

Section `[enrollment]`.

`org_token`, `group` and `name_template` are accepted and stored, but nothing uses them: zero-touch bulk enrollment needs support in Castmill and doesn't work. Pair devices with the [pincode](./pairing.md).

## Where things end up

| Path | Contents |
|---|---|
| `/data/castmill/config/castmill.conf.applied` | Copy of the last applied file (readable by root only) |
| `/data/castmill/config/network/` | The Wi-Fi connection |
| `/data/castmill/config/provisioning.json` | What the agent keeps: time zone, Wi-Fi country, the enrollment keys |
| `/data/castmill/config/proxy.env` | Proxy settings. The agent, the players and OS updates load a checked copy of them (`/run/castmill-proxy.env`) |
| `/data/castmill/config/proxy-ca.pem` | The proxy's certificate (not used yet) |
| `/data/castmill/config/timesyncd.conf` | NTP servers |
| `/data/castmill/identity/pair-as-new` | `pair_as_new` was accepted (readable by root only) |

A [factory reset](../operate/factory-reset.md) erases all of it.
