# Network requirements

A Castmill OS device only makes outgoing connections, and only the ones a signage player needs. Its firewall refuses everything else, in both directions. This page lists what the device connects to, for venues that restrict their network.

## What the device connects to

| What | Destination | Protocol and port |
|---|---|---|
| Castmill: registration, content, commands, OS update status | Your Castmill server (`castmill.net`) | HTTPS, TCP 443 (WebSocket over it) |
| Media and widgets | The hosts your content loads from: Castmill's media storage, and whatever your widgets use (feeds, web pages, video services) | HTTPS, TCP 443; HTTP/3, UDP 443; HTTP, TCP 80 |
| OS updates | `github.com` and the hosts it redirects downloads to (`objects.githubusercontent.com`, `release-assets.githubusercontent.com`) | HTTPS, TCP 443 |
| Time | The NTP servers of `castmill.conf` (`[time] ntp`), or the default pool | NTP, UDP 123 |
| Names | The DNS servers the network gives the device | DNS, UDP and TCP 53 |
| Address | The network's DHCP server | DHCP, UDP 67; DHCPv6, UDP 547 |

If NTP is blocked, the device takes the time from the Castmill server's answers.

## What the firewall refuses

**Incoming:** everything. There is no SSH or any other service on a release image.

**Outgoing:**

- Anything that isn't the web, names, time or address assignment: mail, SSH, file sharing, databases, any other port.
- Anything to the local network except DNS, NTP and DHCP: no web, no ping. The local network is every private and link-local address, and every network the device is directly attached to, whatever its addresses (IPv6 networks often use public ones). A player has no business with the venue's other machines, and one that was compromised couldn't probe them. Integrations with systems on the local network go through Castmill, not through the device.

Refused connections fail at once, they don't time out.

## Proxies

Set the proxy in [`castmill.conf`](../setup/castmill-conf.md) (`[network.proxy]`). The device then also allows connections on the proxy's port, whatever the port and wherever the proxy is: usually on the local network, where nothing else is allowed.

## Content that stops loading

A widget that loads from a server on the venue's local network, or from a port other than 80 and 443, shows nothing on a Castmill OS device. Serve that content over HTTPS on port 443 from a host the device can reach on the internet, or bring it into Castmill with an integration.

Development images allow the whole local network (a Castmill development server, test servers).
