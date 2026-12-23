# zakop Agent Handoff

This repository contains `zakop`, an embedded-first OpenWrt/ImmortalWrt service.
Future Codex sessions should read this file before making changes.

## Project Goal

`zakop` is a policy router for OpenWrt/ImmortalWrt. Routing
decisions must happen before traffic enters Xray. Traffic that should be
direct/bypassed must never enter Xray.

Xray is used only as:

- FakeIP DNS owner.
- TProxy inbound backend.
- Proxy outbound executor.

`zakopd` must not become a transparent TCP/UDP proxy.

## Supported Targets

- OpenWrt 23.05
- OpenWrt 24.10
- OpenWrt 25.12+
- ImmortalWrt 25.12+ has been tested in development.

Only firewall4/nftables is supported. Do not add fw3/iptables support.

## Install Model

The project is embedded-first. Users should install without manually choosing
CPU architecture or binaries:

```sh
sh -c "$(wget -O- https://raw.githubusercontent.com/elllkere/zakop/main/embedded/install.sh)"
sh -c "$(curl -fsSL https://raw.githubusercontent.com/elllkere/zakop/main/embedded/install.sh)"
```

The embedded archive is `dist/zakop-openwrt-embedded.tar.gz` and should contain a
top-level `zakop/` directory.
Xray is the only runtime. The default pack command also writes a byte-identical
`dist/zakop-openwrt-xray.tar.gz` for existing Xray updaters. Keep CPU selection in the installer and extract only the selected target and
shared runtime files into router tmpfs.
Release builds fetch a separate checksum-pinned Xray asset for that target
from the matching tag. For a local test before publication, use
`./embedded/pack.sh --xray-test linux-arm64` for the Cudy TR3000 256MB v1.
This produces `dist/zakop-openwrt-xray-test.tar.gz` with that core inside.
For Xray releases, publish the generated `zakop-xray-release.txt` with the
matching universal archive and core assets. Keep Xray updates pinned to its
tag and archive digest. Use the same update route for the marker, archive and
core. Never fall back to a legacy release channel or a stock Xray binary.

## Runtime Paths

- `/etc/config/zakop`
- `/etc/init.d/zakop`
- `/usr/bin/zakopd`
- `/usr/libexec/zakop/xray`
- `/usr/share/zakop/`
- `/etc/zakop/provider-cache/`
- `/tmp/zakop/zakop.nft`
- `/tmp/zakop/xray.json`
- `/tmp/zakop/routing.lua`
- `/tmp/zakop/xray.log`
- `/var/lib/zakop/`

## Critical Invariants

- zakop routes before Xray.
- nftables decides packet routing before Xray.
- direct/bypass traffic must never enter Xray.
- Xray owns FakeIP and the FakeIP domain mapping.
- Xray stdout/stderr must not be forwarded to OpenWrt system log. The init
  script runs Xray through `/usr/share/zakop/run-xray-log.sh`, which
  writes volatile `/tmp/zakop/xray.log` for the LuCI Logs page to avoid
  persistent flash/overlay writes.
- zakopd must not proxy transparent TCP/UDP traffic.
- zakop must only route LAN client traffic.
- WAN, inbound, router self, and non-LAN prerouting traffic must return.
- DNAT-associated connections, including port-forward replies from LAN servers,
  must return before client proxy policy.
- IPv6 routing is not implemented in v1.
- AAAA for FakeIP-matched domains must not leak real IPv6 while IPv6 routing is
  absent.
- Large CIDR lists must compile into nft sets, not thousands of nft rules.
- Provider is a data source only.
- Rule is routing policy only.
- Creating a rule must not create a provider.
- Creating a provider must not create a rule.
- `match_all` is removed from v1.

## Current Routing Semantics

Client policies:

- absent/default: follow general `routing_mode`.
- `proxy`: force non-reserved TCP/UDP from this client through zakop.
  `option outbound` selects a custom Xray outbound for this client; a
  missing legacy value is normalized to the first custom outbound.
- `direct`: hard bypass. Real DNS only, no FakeIP, nft return before proxy rules.

Routing modes:

- `custom`: selective routing by ordered rules. Unmatched traffic follows
  `default_outbound`, currently only `direct`.
- `simple`: single-rule mode using `simple_*` fields in `config main`. It does
  not create or mutate `config rule` sections.
- `global`: all LAN client TCP/UDP goes to proxy except direct clients and
  reserved/local destinations.

Client rules use `config client_rule` and `option client_ip` to scope a rule
to a configured IPv4 client. They run in order before shared rules for clients
with the default policy in custom and simple modes. `option override` refers
to a shared rule's stable `rule_id` (or its named UCI section), inheriting its
matchers while using the client rule's action and outbound. Inactive or missing
shared rules leave their overrides inactive. Scoped FakeIP lookups use a
separate TProxy listener so a domain match cannot override an outbound already
selected by a client IP/CIDR rule. Client rules and their references are included
in rule backups.

## Current DNS Model

- `dns_listen` is the local zakopd DNS server/listener used by dnsmasq.
- zakopd is a DNS policy forwarder only. It must not implement normal-path DoH,
  DoT, or DoQ transport clients.
- Xray handles DNS transport through three local DNS listeners:
  `core_dns_fakeip` (`127.0.0.1:15353`),
  `core_dns_real_direct` (`127.0.0.1:15354`), and
  `core_dns_real_proxy` (`127.0.0.1:15355`).
- Accept legacy `singbox_dns_*` and `singbox_dns` as fallbacks. Ignore `singbox_bin`.
- `real_dns_mode` is `direct` or `proxy`.
- `real_dns_outbound` selects the custom outbound used by the real-proxy DNS
  listener when `real_dns_mode=proxy`; do not use `proxy_default`.
- `real_dns_transport` is `udp`, `tcp`, `tls`, or `https`.
- `real_dns_server` may be `host` or `host:port`; LuCI saves `host:port` using
  the default port for the selected transport when no port is entered.
- `real_dns_server_name` and `real_dns_path` describe the upstream used by
  generated Xray DNS servers. LuCI combines these into one DoH server/path
  field for HTTPS.
- `real_dns_upstream` and `dns_upstream_*` are legacy compatibility mirrors.
- FakeIP DNS decisions forward DNS wire queries to Xray FakeIP DNS.
  Direct/real DNS decisions forward DNS wire queries to the selected Xray
  real DNS listener.
- DNS queries originating from loopback, a router-owned address, or any
  non-LAN source must always use real DNS and must not receive FakeIP. Router
  self traffic is excluded from nft/TProxy policy, so returning FakeIP to the
  router would make matched destinations unreachable.
- dnsmasq `addsubnet=32` is used only as local metadata so zakopd can recover
  the original LAN client IP. zakopd must strip EDNS Client Subnet before
  forwarding DNS queries to Xray/public resolvers.
- When `manage_dnsmasq=1`, nftables redirects plain IPv4 LAN TCP/UDP port 53
  traffic to the router dnsmasq. This keeps DNS from clients behind a bridge/AP
  on the FakeIP policy path even when they select another classic DNS server.
  DoH/DoT are not intercepted.
- Domain proxy rules in custom and simple mode may use FakeIP. Direct clients,
  direct rules, provider/CIDR-only rules, and global mode use real DNS.
- A rule may mix domain matchers with provider/CIDR/IP matchers. Domain matchers
  are DNS-phase only; provider/CIDR/IP matchers are packet/nft-phase only. This
  is not an AND between domain and IP.

## Rule Matcher Semantics

Domain matchers are literal string operations, not DNS-aware matching.

- `domain_equals`: `normalizedDomain == normalizedValue`
- `domain_contains`: `strings.Contains(normalizedDomain, normalizedValue)`
- `domain_starts_with`: `strings.HasPrefix(normalizedDomain, normalizedValue)`
- `domain_ends_with`: `strings.HasSuffix(normalizedDomain, normalizedValue)`

Exclude fields use the same semantics:

- `exclude_domain_equals`
- `exclude_domain_contains`
- `exclude_domain_starts_with`
- `exclude_domain_ends_with`

Normalization:

- lowercase
- trim spaces
- trim trailing dot
- ignore empty values

For root + subdomains use both:

```uci
list domain_equals 'example.com'
list domain_ends_with '.example.com'
```

LuCI must not write deprecated matcher names:

- `domain_keyword`
- `domain_suffix`
- `domain_prefix`
- `domain_exact`

Rules can be filled from multiple LuCI input modes without changing matcher
semantics:

- domain fields: current `domain_*` and `exclude_domain_*` list fields
- domain textbox: writes the same `domain_*` and `exclude_domain_*` UCI lists
- domain providers: `list domain_provider`, selected from remote provider cache
- IP/CIDR list/textbox: `list ip_cidr`, IPv4 addresses become `/32`
- IP/CIDR providers: `list ip_provider`, selected from remote provider cache
- packet-only protocol/port matchers: `list proto 'tcp|udp'`, `list src_port`,
  and `list dst_port`; ports accept `443` or `1000-2000`
- local `domain_file`, `ip_file`, and legacy `file` are parser compatibility
  paths, not the primary LuCI UX

Protocol and port matchers only apply to provider/CIDR/IP nft rules. DNS/domain
FakeIP matching must ignore ports because DNS phase has no packet port.

## Current Provider Model

- Provider is a reusable remote data source.
- Provider types are `domain` and `ip`.
- Provider source is `url` by default. URL providers download plain text lists
  from `url` into
  `/etc/zakop/provider-cache/`. Do not use `/var/lib/zakop/providers/` as the
  default cache location because OpenWrt `/var` may be volatile.
- Provider source may be `script`. Script providers keep `type=domain|ip`,
  set `source=script`, and use an absolute `script_path`. The script returns
  one domain/IP/CIDR per line either on stdout or by writing the final result to
  the temp file path in `ZAKOP_PROVIDER_OUTPUT`; zakopd reads that file only after
  the script exits. zakopd still normalizes, filters IPv4 for IP providers,
  writes the standard cache, and updates metadata. Scripts may use
  `ZAKOP_PROVIDER_*` environment variables; with `update_via=proxy`, zakopd starts
  the temporary update proxy and exports `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`.
- Legacy `local_path` values under `/var/lib/zakop/providers/` are treated as
  default provider cache paths and resolved to `/etc/zakop/provider-cache/`.
- Missing provider caches must not abort compile/startup. zakop should warn and
  compile that provider reference as empty until `zakopd providers update [name]`
  succeeds.
- `zakopd providers update [name]` updates URL providers using `curl` and script
  providers by executing `script_path`.
- LuCI Providers exposes `Update all`, which saves UCI and runs one named
  `zakopd providers update -defer <name>` request at a time to avoid LuCI XHR
  timeouts. Report failures, continue with later providers and run
  `zakopd providers apply` once after the sequence. Single updates and cron
  use `zakopd providers update <name>` with immediate application.
- Provider data updates must not restart the service. Update only changed
  rule sets in one nft transaction. Prepare the replacement Lua router before
  committing a mixed batch and publish DNS rules after Xray acknowledges.
  Preserve the last working policy on error. Keep subscription updates separate.
- LuCI Providers page can import built-in IP provider presets for Cloudflare
  (`https://www.cloudflare.com/ips-v4/`), Telegram
  (`https://core.telegram.org/resources/cidr.txt`), Akamai
  (`/usr/share/zakop/providers/akamai-ipv4.sh`), AWS CDN
  (`/usr/share/zakop/providers/aws-ipv4.sh`), AWS Full
  (`/usr/share/zakop/providers/aws-full-ipv4.sh`), and AWS Full EU
  (`/usr/share/zakop/providers/aws-full-eu-ipv4.sh`), and Google Cloud Europe
  (`/usr/share/zakop/providers/google-cloud-eu-ipv4.sh`). Installer must not create
  these provider sections automatically. Presets are convenience data sources
  only: they must be created with `auto_update=0` and no rules.
- IP provider updates save only valid IPv4 CIDR/address entries; IPv6 entries
  from mixed feeds such as Telegram are ignored.
- `auto_update=1` creates zakop-owned cron entries, similar to protocol
  subscriptions. Fixed-time scheduling uses `update_schedule=time`.
  Providers support `update_hour` and `update_minute`; missing
  `update_minute` defaults to `5` for backward-compatible cron timing.
  Providers and subscriptions may instead use `update_schedule=interval` with
  `update_interval_minutes` set to `15`, `30`, `60`, `120`, `180`, `360`,
  `720`, or `1440`.
- `update_via=direct|proxy` follows the subscription update model and must not
  route router-self traffic through nftables.
- Rules reference providers with `domain_provider` or `ip_provider`.
- Creating or updating a provider must not create rules.
- LuCI Providers page may offer an import preset button for community domain
  sources and built-in IP URL/script sources. It must only create provider
  sections, with `auto_update=0`, and must not create rules.

## Current Outbound Model

- Built-in outbound tags are `direct` and `blocked`.
- Do not create UCI sections for built-ins. Direct traffic bypasses the core.
  Xray's default outbound must be a blackhole. Preserve UCI tag and port order.
  Isolate incompatible profiles without silently rerouting their traffic.
  Keep compatibility notes in Outbounds only and disable unsupported choices.
- When zakop preserves a setting and the bundled Xray accepts it without
  warnings, do not warn or restrict selection. Client-specific hints such as
  support-x25519mlkem768 on REALITY are not partial imports. Preserve the
  requested fingerprint, including Hysteria2 fp=edge. Report actual dropped
  settings, core deprecations and incompatibilities separately.
- Creatable outbound types are `vless`, `hysteria2`, `shadowsocks`, and
  `trojan`.
- Custom outbounds use stable UCI section/tag IDs plus editable `label`.
- Custom outbounds do not have an enable/disable switch in v1.
- Outbounds LuCI uses a compact responsive card grid with search by name,
  address, tag and protocol. Cards show the label, protocol, server:port and
  URLTest delay, with Test/Edit/Delete actions. Display order defaults to
  UCI section order. Users may choose natural alphabetic name order (ignoring
  decorative flag/emoji prefixes) or successful URLTest delay ascending; without measurements
  this leaves the current order unchanged. Failed/unmeasured nodes follow
  measured nodes. Keep measurements and sorting across form redraws; display
  sorting must never mutate UCI order. Reuse LuCI GridSection nodes
  and modal lifecycle; protocol details and editable fields belong in Edit.
  Pools and subscriptions retain their separate sections.
- Outbounds LuCI exposes a latency test. It runs `zakopd outbounds latency -progress [tag]` as a background
  LuCI job, polls results with short direct CGI-IO calls, and updates cards
  incrementally. Job start/status must not use rpcd file.exec. Transient status
  timeouts retry the same job; transport errors must not mark a proxy as failed.
  Skip no-op UCI commits before testing to avoid config.change reloads.
  The backend shares one temporary Xray per batch of up to 32 nodes and
  limits URLTest concurrency to four; individual failures do not stop the batch.
  Use curl through temporary loopback HTTP inbounds, with one warm-up pass.
- Expose Xray-compatible TLS, REALITY, transport and Shadowsocks controls.
  Keep legacy UCI settings until explicitly cleared by the user. Hide
  REALITY public key/short ID until REALITY is enabled.
- `proxy_default` is deprecated. LuCI must not create or offer it.
- Old rules with `option outbound 'proxy_default'` may be normalized to
  the first custom outbound for compatibility.
- Outbound selectors do not expose `Auto` or an empty `Select outbound`
  choice. When a selection is missing, LuCI and config compatibility loading
  use the first custom outbound in UCI order.
- LuCI must not create a proxy rule when no custom outbound exists.
- Each proxy rule routes through its own selected outbound. IP/CIDR rules use
  per-outbound nft TProxy targets; FakeIP domain rules use Xray reverse
  mapping followed by ordered domain rules in `routing.lua`.
- `config outbound_pool` provides strict-priority failover across two or more
  unique concrete custom outbounds. Nested pools are unsupported. Probe fixed
  targets through local tunnels and use the local Xray API to select the first
  healthy member. Recheck members in priority order to return to a
  recovered higher-priority member. Pools are selectable everywhere a custom
  outbound is selected, including temporary update paths, which retry concrete
  pool members sequentially.
- Startup must not enable nft/TProxy policy or point dnsmasq at zakopd until an
  end-to-end query through zakopd and the selected Xray real-DNS listener
  succeeds.
- Do not implement `reload_service()` by calling `start_service()` directly.
  Network/config reloads must use rc.common's procd-aware start wrapper so the
  service definition is actually submitted before `service_started()` runs.

## Current Import / Subscription Model

- Manual imports and subscriptions create normal `config outbound` sections.
- Imported nodes are selectable by rules through the same outbound tag dropdown
  as manual profiles.
- LuCI import and subscription management lives on the Outbounds page. Do not
  add a separate Imports tab unless the user explicitly asks for it.
- Imported outbound sections should carry `option imported '1'`; subscription
  nodes also carry `option subscription '<subscription_name>'`.
- Subscriptions have no enabled flag. Legacy `enabled` is ignored; only
  `auto_update` controls scheduling. URL is read-only in the table and editable
  in the modal. Update saves the modal and configuration before downloading,
  including for newly created subscriptions; Save & Apply is not required.
- Subscription nodes are ordinary editable outbounds in the main Outbounds
  table. A later update of the same subscription overwrites those nodes again.
- `config subscription '<name>'` supports `label`, `url`,
  `auto_update`, `update_schedule`, `update_hour`, `update_minute`,
  `update_interval_minutes`, `update_via`, and `update_outbound`.
- Supported import URI schemes are `vless://`, `hysteria2://`/`hy2://`,
  `ss://`, and `trojan://`.
- `zakopd import-uri -file <path>` imports one or more share links from a local
  file.
- `zakopd subscriptions update [name]` downloads subscriptions and replaces only
  nodes belonging to that subscription.
- The Outbounds subscriptions section exposes `Update all`, which saves UCI and
  runs one named `zakopd subscriptions update <name>` request at a time to avoid
  LuCI XHR timeouts. A failed subscription must not stop later subscriptions;
  restart zakop once after the entire sequence.
- Subscription downloads use the system `curl` binary, not Go `net/http`, to
  keep embedded multi-architecture `zakopd` binaries small.
- `auto_update=1` is implemented by zakop-owned cron entries in
  `/etc/crontabs/root`; preserve user cron lines and only rewrite the marked
  zakop block.
- `update_via=direct` uses direct curl fetching. `update_via=proxy` uses a
  temporary Xray HTTP inbound and a selected custom outbound; it must not
  route router-self traffic through nftables.
- The zakop self-updater uses `config main` options `update_via=direct|proxy`
  and `update_outbound`. Proxy mode downloads the version marker, installer,
  and release archive through the same temporary Xray HTTP proxy;
  it must not add router-self nft/TProxy rules.
- Subscription update intervals are stored in UCI for scheduling/UX; manual
  update is currently the explicit LuCI action.

Do not assume a LuCI issue is fixed until it has been checked on an actual
OpenWrt/ImmortalWrt LuCI instance.

## Forbidden Changes

- Do not add IPv6 routing in v1.
- Do not implement a transparent TCP/UDP proxy in zakopd.
- Do not implement a custom FakeIP allocator in v1.
- Do not add fw3/iptables support.
- Do not route WAN/inbound/non-LAN prerouting traffic.
- Do not overwrite or remove `/usr/bin/sing-box`. Only clean up the idle
  zakop-managed binary after two verified Xray starts and after committing
  the upgrade. Preserve it for rollback on any startup failure.
- OpenWrt uclient-fetch rejects wget's -t flag. Test the wget path without
  curl when modifying the installer or upgrader.
- Do not make providers create rules or rules create providers.
- Do not generate thousands of nft rules for CIDR lists.
- Do not reintroduce `match_all`.

## Local Commands

```sh
go test ./...
node scripts/test-luci-runtime.js
python3 scripts/test-luci-jobs.py
sh -n embedded/*.sh scripts/*.sh embedded/files/usr/share/zakop/*.sh embedded/files/usr/share/zakop/providers/*.sh
sh -n embedded/files/usr/share/zakop/providers/*.sh
jq empty embedded/files/usr/share/luci/menu.d/*.json
jq empty embedded/files/usr/share/rpcd/acl.d/*.json
node --check embedded/files/www/luci-static/resources/view/zakop/*.js
./embedded/pack.sh
./scripts/test-archive.sh
```

If Go cache under `$HOME` is read-only in the sandbox, use:

```sh
GOCACHE=/tmp/zakop-go-cache go test ./...
GOCACHE=/tmp/zakop-go-cache ./embedded/pack.sh
```

## Documentation Lookup

When changing LuCI JavaScript under
`embedded/files/www/luci-static/resources/view/zakop/`, query the current
OpenWrt LuCI documentation with Context7 before relying on `form` or `uci` API
details. Verify names and behavior for `form.Map`, sections, option flags,
save hooks, and `uci.sections`/`uci.set` persistence.

## Xray-core upgrades

The Xray backend uses a pinned build in `experimental/xray/build.sh`.
See `docs/XRAY_PREVIEW.md`. On every Xray-core upgrade, check the target
release notes, official documentation and source for native replacements for
each of these changes separately.

- `fakedns.patch`, `state.go.in` and `cache.go.in` save and restore the core's
  FakeDNS mappings in a private volatile directory (`ZAKOP_XRAY_CACHE_DIR`).
  An old FakeIP must still resolve to its domain before any new DNS query
  after a graceful restart or a crash following a completed snapshot.
- `connectivity.patch` and `probe/target.go` guard direct burstObservatory
  connectivity requests. Check every resolved destination before connecting,
  exclude local and reserved networks, disable redirects and environment
  proxies, and keep recording failed proxy probes when the direct check is
  blocked. Run `TestCoreConnectivityGuard` with the bundled core.
- `routing.patch` and `routing.go.in` let the supervised Xray replace a
  validated Lua router without interrupting existing streams. Check
  `TestCoreProviderRefresh` with the bundled core.
- `doh.go.in` provides the `zakop-doh` outbound. Verify forwarding of DNS
  messages including non-A/AAAA queries over authenticated HTTPS, with the
  configured server name and path, directly and through a selected outbound
  or pool. Built-in DoH for IP lookups alone is insufficient. Preserve the
  selected path on failure and never fall back to plaintext DNS.

Prefer native equivalents once verified. Adapt the generator, startup options
and tests, then remove only the superseded changes. Port and rebuild any
remaining changes against the new source. Update the version, verified source
SHA-256, toolchain as needed and preview documentation. Never silently replace
a build requiring these extensions with a stock binary, including in an updater.

Build for the supported targets. Run the integration tests with both binary
paths set and check that the relevant cases actually ran, especially
`TestCoreFakeDNSRestart`, `TestCoreStreamDNS` and `TestCoreStrictPriority`.

```sh
XRAY_BIN=/absolute/path/to/stock-xray XRAY_ZAKOP_BIN=/absolute/path/to/zakop-xray \
  go test -count=1 -v ./internal/xray ./cmd/zakopd
```

## Distribution Rebuild

After making repository changes, rebuild the embedded distribution archive and
validate it:

```sh
GOCACHE=/tmp/zakop-go-cache ./embedded/pack.sh
./scripts/test-archive.sh
```
