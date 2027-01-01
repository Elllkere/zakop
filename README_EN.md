# zakop

`zakop` is an OpenWrt/ImmortalWrt-first policy router. Routing
decisions are made with firewall4/nftables before traffic reaches Xray.
Xray is used only as the FakeIP DNS owner, TProxy inbound backend, and proxy
outbound executor.

Russian README: [README.md](README.md)

For Windows, see [zakopW](https://github.com/Elllkere/zakopW).

## Install

```sh
sh -c "$(wget -O- https://raw.githubusercontent.com/elllkere/zakop/main/embedded/install.sh)"
```

or:

```sh
sh -c "$(curl -fsSL https://raw.githubusercontent.com/elllkere/zakop/main/embedded/install.sh)"
```

The installer downloads `zakop-openwrt-embedded.tar.gz` from:

```text
https://github.com/elllkere/zakop/releases/latest/download/
```

For mirrors set `ZAKOP_BASE_URL` for the archive and `ZAKOP_XRAY_BASE_URL` for the matching core assets.

When migrating from sing-box, save your previous archive and UCI configuration
off the router. After two verified Xray starts the installer removes the idle
zakop-managed binary at `/usr/libexec/zakop/sing-box`. The system package
stays installed. Use **Outbounds → Update all** and reimport affected manual
links to recover previously skipped settings. See [migration tests](docs/XRAY_VALIDATION.md).

When a subscription contains numeric placeholders such as `120:443`, zakop
requests JSON from the same URL with `User-Agent: Happ/2.0 zakopW/1` over the same route.
If a previously matched balancer is unavailable, zakop keeps its saved
profile and tag, reports a warning and updates the other nodes.
Each Xray balancer appears as a single outbound. Expand the server count
to see the addresses and fallback. Unsupported entries stay editable.

For migration from the former `neto` namespace, including automatic in-place
migration and clean reinstall instructions, see
[docs/MIGRATION_FROM_NETO.md](docs/MIGRATION_FROM_NETO.md).

Auto-update schedules default to fixed-time mode. Providers and subscriptions
can use interval mode with `option update_schedule 'interval'` and
`option update_interval_minutes '360'`. Supported intervals are `15`, `30`,
`60`, `120`, `180`, `360`, `720`, and `1440` minutes.

Provider downloads from LuCI, cron and the CLI refresh nftables sets and
domain rules in place. `Update all` applies successful downloads once at the
end. Retry a failed refresh with `zakopd providers apply`. Connections whose
destination changes routes may need to reconnect. Subscription updates and
Save & Apply can still restart the service.

The LuCI Providers page can import provider presets. It includes community
domain provider sources for Telegram, TikTok, Twitter, YouTube, Meta, Discord,
and Anime from `itdoginfo/allow-domains`, plus built-in IP presets such as
Cloudflare, Telegram, Akamai, AWS, and Google Cloud scripts. This only creates provider
sections with `auto_update '0'`; rules are configured separately.

Domain provider cache accepts one or more whitespace-separated domains per
line. Each domain entry is matched as the root domain and its subdomains, so
`x.com` matches both `x.com` and `api.x.com`.

## Uninstall

Normal uninstall keeps `/etc/config/zakop` and `/etc/zakop` for later reinstall:

```sh
/usr/share/zakop/uninstall.sh
```

Full removal including config:

```sh
/usr/share/zakop/uninstall.sh --purge
```

The script stops the service, reverts zakop-owned dnsmasq settings, and removes
installed zakop binaries, LuCI files, runtime files, and DNS restore state under
`/etc/zakop/dnsmasq-state/`. Provider cache under `/etc/zakop/provider-cache/` is
kept unless `--purge` is used.

Publish the archives, matching Xray assets, source and version markers
together as described in [the release guide](docs/RELEASE.md).

## Core Model

Bad model:

```text
LAN all traffic -> Xray -> direct/proxy
```

zakop model:

```text
LAN DNS -> dnsmasq -> zakopd -> selected Xray DNS listener
LAN traffic -> nft decides before Xray
```

Direct/bypass traffic must not enter Xray.

Client `proxy` policy forces non-reserved TCP/UDP from that LAN client through
zakop and selects a custom Xray outbound for that client.

Each proxy rule independently uses its selected custom outbound. Outbound
selectors have no empty `Auto` choice: the first custom outbound is selected
initially, and LuCI does not create a proxy rule when none exists.

The Outbounds page can test every proxy profile or one selected outbound and
sort the results by HTTP latency. The same JSON report is available with
`zakopd outbounds latency` for all outbounds or
`zakopd outbounds latency <tag>` for one outbound.

The page also supports strict-priority failover pools. zakopd checks members in
list order, selects the first reachable outbound, moves to the next member when
it fails, and automatically returns to the primary after recovery. Pools can be
selected by rules, proxy clients, simple mode, proxy DNS, and
subscription/provider/zakop update settings.

```uci
config outbound_pool 'main_pool'
	option label 'Main failover'
	list outbound 'primary'
	list outbound 'backup'
	option check_url 'https://www.gstatic.com/generate_204'
	option check_interval '60'
```

## Status

Supported:

- OpenWrt 23.05+
- OpenWrt 24.10+
- OpenWrt 25.12+
- ImmortalWrt 25.12+
- firewall4/nftables
- IPv4 routing

Not in v1:

- IPv6 routing
- fw3/iptables
- transparent TCP/UDP proxy inside zakopd
- custom FakeIP allocator
- `.ipk` packaging

## Requirements

Use OpenWrt or ImmortalWrt with firewall4, nftables and an IPv4 LAN.
The installer selects the matching checksum-pinned zakop Xray build.
Allow space for the archive and selected binaries in temporary storage
and for both versions on the overlay during an upgrade. Minimum memory
requirements with Xray still need verification on hardware.

## DNS Semantics

- Domain proxy rules in `custom` and `simple` mode use FakeIP.
- Provider/CIDR/IP rules use real DNS so nftables can match real destination
  IPs.
- Direct rules and direct clients always use real DNS.
- `routing_mode=global` uses real DNS by default.
- Mixed domain + provider/CIDR/IP rules are allowed; domain matchers are DNS
  phase only, provider/CIDR/IP matchers are packet/nft phase only.
- `proto`, `src_port`, and `dst_port` are packet/nft phase only and never affect
  DNS/FakeIP matching.

## Logs

Xray stdout/stderr is not forwarded to OpenWrt `logread` / LuCI System Log.
zakop writes Xray process logs to volatile `/tmp/zakop/xray.log` and
exposes them on the LuCI `Logs` page. The default path is under `/tmp` to avoid
persistent flash/overlay writes.

## Docs

The main docs are currently maintained in Russian:

- [Architecture](docs/ARCHITECTURE.md)
- [Router testing](docs/ROUTER_TESTING.md)
- [Outbounds](docs/OUTBOUNDS.md)
- [Testing](docs/TESTING.md)
- [Decisions](docs/DECISIONS.md)
- [Roadmap](docs/ROADMAP.md)
- [Release process](docs/RELEASE.md)
