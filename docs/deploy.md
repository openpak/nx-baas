# Deploy: nx-baas

## HOME Chat

Allow outbound HTTPS to community.openpak.org and deploy the Website
Chat Lite build with selected-player login before activating this adapter.
The proxy forwards only the Chat Lite assets and allowlisted Community API
routes (including `POST /api/v1/users/@me/openpak/switch-home-alerts` for
the per-Switch-profile notification toggle).
Set `NX_HOME_CHAT=0` and restart to restore the prior HOME page and disable
the Lhub login grant. Leave unset for normal Chat. For single-device isolation,
setting `NX_HOME_CHAT_STATIC_SHA256` to a comma-separated list of lowercase SHA-256
prefixes (>=12 hex characters) of lowercased NA IDs serves a minimal static `200 OK` HTML check page
directly on `/` (no scripts, external stylesheets, CSP, or keep-alive) for 120 s
after a matching silent Lhub launch; leave unset in normal operation. Test opening and closing
from HOME with a linked profile and confirm the player before sending.
Membership prompts and the Rewards applet use separate routes.

## Environment

Env: `NX_ADDR`, `NX_DATA`, `ACCOUNT_API`, `OPENPAK_SECRET`, `OPENPAK_ADMIN_KEY`,
`BAAS_SIGNING_KEY`, `BAAS_KID`, `NX_CA_DIR` (optional `ca.pem`/`ca.key` to sign the server cert),
`NX_INTERNAL_KEY` (the game API's `/internal` routes refuse everything without it),
`ACCOUNT_ERASE_KEY` (account erasure, below; unset: the route answers 503),
`CHAT_GRPC_ADDR` (optional `openpak/chat` gRPC address for Lhub direct messages; unset: `/_openpak/chat/*` answers 503),
`CHAT_INTERNAL_KEY` (shared `x-internal-key` metadata sent to `openpak/chat` when `CHAT_GRPC_ADDR` is set),
`SPLATOON2_LEAGUE_URL` (optional HTTP URL for Splatoon 2 League Battle rankings JSON served by `switch-nex`, default `http://host.containers.internal:22322/api/v1/league.json`, used by the `app.splatoon2.nintendo.net` in-game webview).

## Account erasure

`DELETE /internal/accounts/{account_id}/data` on the game-API listener (`NX_API_ADDR`, :20070,
container-network only, never routed by Traefik), `Authorization: Bearer $ACCOUNT_ERASE_KEY`.
It uses the one erase key the website finaliser sends to every service, not `X-Internal-Key`.
It deletes from baas.json (users, device accounts, NA map, friend-request ids, other users'
block/favourite/preference entries naming the erased user), invitations.json (sent and
received rows, groups), acbaa.json (profile, resources, names, island, uid moves, best friends
and requests, entries in other players' lists, message cards, dream lands and history,
upload tickets, Happy Home Network planner profile/follows/resorts, and user icons),
owned binary blobs in `nxbaas_blobs`, and accounts.json (the projection, last), all in
Postgres. The `account_deleted` core event does the same. Answers
`{"service":"nx-baas","rows":N}`; idempotent. Not touched: `harbor-devices.json` (consoles, no
account link), `pctlDevices` (console keyed, owned by nx-pctl) and error-report files.

## Required services

The eShop, Penne, parental controls and BCAT live in their own services: nx-shop, nx-penne,
nx-pctl and nx-bcat ([`docs/service-split.md`](service-split.md)). nx-baas does not serve
them, it only forwards what still reaches it, so **`NX_SHOP_URL`, `NX_PENNE_URL` and
`NX_PCTL_URL` are required**: without one the process exits at startup naming the missing
variable. `NX_BCAT_URL` is optional, because Traefik routes the bcat hosts straight to nx-bcat;
unset, any bcat request that still lands here gets `404 {}` and one log line. The services
ask this one about accounts on `/internal/identity` (game-API listener, strict
`NX_INTERNAL_KEY`).

## PlayFab forwarding

PlayFab is a separate service under `platforms/switch/games/playfab`. Set
`NX_PLAYFAB_URL=http://openpak-playfab:22650` to forward Core Keeper
(`94845.playfabapi.com`), Minecraft Bedrock (`20ca2.playfabapi.com` and
`b980a380.minecraft.playfabapi.com`), Minecraft Dungeons
(`c839e.playfabapi.com`), Minecraft Dungeons II
(`83156.playfabapi.com` and `511ee.playfabapi.com`), Minecraft Legends
(`1401d.playfabapi.com`), DOOM + DOOM II (`a0c71.playfabapi.com`), Super Animal Royale
(`d36d.playfabapi.com`), and Grounded (`db8c6.playfabapi.com`)
before body/debug logging. `nso-bridge.game.idtech.services` (`POST /api/token`) is
answered directly by `nx-baas` after verifying the Switch NSA `id_token` so DOOM + DOOM II
receives `claims.nintendo.hm: true`. Deploy playfab v0.4.3 or later first for Minecraft
Nintendo service-account login and entity tokens. Titles without a configured
route
still receive the SDK's 503 envelope. `/internal/switch/identity` returns the
verified `application_id` when called with an `id_token`; PID/openpak lookups
do not assert application scope.

## Grounded forwarding

Set `NX_GROUNDED_URL=http://openpak-grounded:23580` to stream Grounded's Shared
Worlds (`as-maine-sharedsave-prod.azurewebsites.net`) and Community Playgrounds
(`as-maine-playground-prod.azurewebsites.net`) requests directly to `groundedd`
before the shared 1 MiB body read. `/internal/` paths on these hosts are refused.

## Minecraft Bedrock forwarding

Set `NX_MINECRAFT_BEDROCK_URL=http://openpak-minecraft-bedrock:23590` to stream
Minecraft Bedrock's service hosts (`*.minecraft-services.net`,
`signals.minecraft.net`, `launch.minecraft.net`, `marketplace.minecraft.net`,
and `*.realms.minecraft.net`, including WebSocket upgrades for NetherNet
signaling) directly to `bedrockd` (`openpak/minecraft-bedrock`) before the
shared 1 MiB body read. `/internal/` paths on these hosts are refused.

## Minecraft Dungeons / Dungeons II forwarding

Set `NX_MINECRAFT_DUNGEONS_URL=http://openpak-minecraft-dungeons:23520` to stream
Minecraft Dungeons and Minecraft Dungeons II (`Spicewood`) traffic
(`vex.minecraftservices.com`, `vex-staging.minecraftservices.com`,
`s2s-vex.minecraftservices.com`, `api.minecraftservices.com`,
`launchercontent.mojang.com`, including WebSocket
upgrades and cloud hero SAS save blobs) directly to `dungeonsd`
(`openpak/minecraft-dungeons`) before the shared 1 MiB body read. `/internal/`
paths on these hosts are refused.

## DOOM + DOOM II Mods forwarding (OpenDoom)

Set `NX_DOOM_URL=http://openpak-open-doom:20164` to stream DOOM + DOOM II
Bethesda.net BDK v2 and UGC Mods v2 traffic (`api.bethesda.net` and
`ugcmods.bethesda.net`, including range-capable `.wad` downloads) directly to
`open-doom` (`openpak/open-doom`) before the shared 1 MiB body read.
`/internal/` paths on these hosts are refused.

## OpenPak backend (`ACCOUNT_BACKEND=openpak`)

Identity source is the OpenPak account core over internal gRPC instead of
the earlier account server. BAAS behavior is unchanged; the Switch identifier
projection (pid, baas user id, friend code) is owned here, bound to core
accounts via `Links` (namespace `switch`).

```
ACCOUNT_BACKEND=openpak
ACCOUNT_GRPC_ADDR=127.0.0.1:7000   # account core internal gRPC
ACCOUNT_INTERNAL_KEY=…             # core fail-closed key (>=32 bytes)
WEBSITE_INTERNAL_URL=…             # website base URL; with the key below, a
WEBSITE_INTERNAL_KEY=…             # console's uploaded picture becomes the
                                   # account's avatar. Unset: kept here only.
NEX_SIGNING_KEY=…                  # openpak signing key (>=32 bytes); title
                                   # servers list this as their trusted issuer
SWITCH_NAMESPACE=switch
```

Projection store: `$NX_DATA/accounts.json` (account_id → pid/baas id/friend
code). Identifiers are minted once per account and never migrate (PRD
SW-01/SW-04). The earlier account backend stays available (`ACCOUNT_BACKEND` unset)
until cutover is accepted.

## PROXY protocol (real console IP)

The TLS listener (`NX_ADDR`, default `:443`) automatically unwraps PROXY protocol v1 and v2
headers from private, loopback, or link-local peers (e.g. Traefik's SNI-passthrough TCP
router) and passes headerless TLS streams through untouched. Public peers are never trusted
to supply a PROXY header.

To expose the console's real WAN IP to `/v1/ip` (Switch System Settings → Test Connection)
and logs, enable `proxyProtocol: { version: 2 }` on Traefik's `nx-baas` TCP backend service
after deploying a build with `proxyproto.go`.

## Operations

- Everything the adapter does not recognise is logged in full (`!! UNHANDLED`); that is how
  undocumented console traffic (friend invitations, for one) gets discovered.
- Known scaling ceilings, fine for one console: `ensure` holds the global projection mutex across
  up to three core RPCs and every identity lookup takes it, so console traffic serializes on core
  latency (fix: per-account locks, mint outside the lock); `Identity` is four core RPCs per BAAS
  request with no cache (fix: a short TTL cache).
- `go.mod` uses `replace openpak/account => ../account`, so container builds need the whole
  tree as build context until the core publishes versioned modules.

## Presence storage

Back up the whole database. The service creates `nxbaas_presence` on startup.
Each user has at most one patch per document. A heartbeat changes that row
without rewriting the entire account directory. Reads merge patches for the
current document version. Startup expands the user directory once for the
join and ignores patches for removed users. Keep the ten-second read deadline
and check startup with pending patches before restarting a busy instance.
Full saves fold them into the snapshot and remove
the patches atomically, including when an account is erased.

A rollback to a version without patch support reads the last full snapshot.
Presence can be stale until clients renew their leases. Keep the patch table
through the rollback. A full save from the previous version invalidates older
patches by changing the document timestamp.

## ACNH blob storage

The service creates `nxbaas_blobs` on startup (no extra environment variables required) to store
Animal Crossing: New Horizons postcard bodies, Dream Island metadata/chunks, and Happy Home Network
resort payloads outside `nxbaas_docs` (`acbaa.json`). Requests to `*.acbaa.srv.nintendo.net` bypass
the shared 1 MiB body cap (`16 MiB` for `/api/`, `32 MiB` for `/resources/` uploads). Back up the
whole database; account erasure deletes all rows owned by the erased account.

## Graceful shutdown

Send `SIGTERM` or `SIGINT` and allow at least 10 seconds before a forced stop.
The process drains the console, game API and optional plain HTTP listeners for up to six seconds.
Connections still open at the deadline are closed. A normal stop exits with
status zero. Check the logs for interrupted requests before retrying a write.

## Optional Switch Community alert source

Leave `COMMUNITY_ALERTS_SOCKET` unset until a trusted permission service is
available. This integration requires the existing chat service. Configure
an absolute Unix socket path inside the container and restrict the socket
to the two services. No Internet fallback or redirects are supported.

A device poll of `GET /_openpak/chat/events` can carry one
`X-OpenPak-Community-Installation` header with a random 32-byte installation
secret encoded as 64 lowercase hex characters. Never put it in a query or
proxy logs. A chat device bearer must also match the current PID mapping
and pass account checks at response time. A lobby session alone is insufficient.

When enabled, device token issuance adds the optional signed claim
`openpak:alert_link` containing the SHA-256 digest of the domain prefix
`switch-alert-link-v1`, a zero byte and the active link ID. The account
backend must return an active link for the exact player and an active
account. An unavailable lookup at issue time leaves the token usable for
ordinary chat only. Tokens issued before activation or a link change need
renewal for alerts (restart the poller or wait for renewal). Before the
snapshot and before returning a signal, repeat the live link check with
a 500 ms timeout per lookup. On failure omit the field. This check is in
addition to standalone installation consent. It does not erase existing consent when
a new device token is issued.

For HOME registration, updated msgd prefixes the installation header
with `home-`. Hash only the 64 lowercase hex characters following the prefix.
Send the same private fields and the verified link digest as `link_sha256`
to `/v1/switch/home`. Never accept a client-supplied link digest. HOME follows the verified active player without a browser registration.
For HOME only, X-OpenPak-Chat-Preview: 1 adds preview "1" to the socket
request. Accept at most 2048 bytes with signal, name, text and a 16-hex
avatar reference for a notifying response. Return community_preview
(from_username, preview, from_nsa_id) only after revalidating the live
link. When a HOME poll returns a notifying signal (`:1`), nx-baas also sends
an async `POST /internal/penne/device-messages` (`name: "lhub_lamp"`,
`receivers: "home"`) to `nx-penne` so `qlaunch` lights the native `L_New`
unread dot on the first HOME button (`RdtBtnLR`); opening OpenPak Chat clears
the dot automatically. Legacy clients receive only community_dm. Never log
response bodies.

For standalone Chat the server sends a single JSON POST to `/v1/switch/snapshot` on the socket
when returning events or completing an idle poll. The fields are `account`
(the OpenPak account ID) and `installation_sha256` (lowercase hex SHA-256
of the ASCII header value). The provider must verify the exact installation
and account have active consent, check eligibility, and suppress blocked,
muted or already read DMs. It must revoke access on sign-out or unlinking.
Return 204 on denial. A successful 200 body is exactly 51 ASCII bytes,
with no trailing newline, in the form `grant:sequence:notify`. Use a fresh
32-digit lowercase hex grant per consent epoch, a 16-digit lowercase hex
monotonic sequence and 1 for an eligible alert or 0 for silent advancement.
Do not include message data. The optional JSON field `community_dm` contains
only this value. Lookup failures, malformed bodies and timeouts (500 ms)
omit the field and leave the normal chat response available.

This adapter alone does not provision installation secrets, register
consent or enable Switch background delivery.
