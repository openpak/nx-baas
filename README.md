# Switch BAAS Server

OpenPak's Switch BAAS Server.

| | |
| --- | --- |
| Network | Nintendo Switch |
| Role | BAAS and Nintendo Account servers for a real CFW Switch: identity, friends, presence and invitations |
| Depends on | [`nx-shop`](https://github.com/openpak/nx-shop), [`nx-penne`](https://github.com/openpak/nx-penne), [`nx-pctl`](https://github.com/openpak/nx-pctl) (required), [`nx-bcat`](https://github.com/openpak/nx-bcat) (optional), [`chat`](https://github.com/openpak/chat) (optional), [`account`](https://github.com/openpak/account) |
| Image | `ghcr.io/openpak/nx-baas` |
| Licence | AGPL-3.0-only |

## What it serves

| Endpoint | What |
| --- | --- |
| `*.baas.nintendo.com`, `accounts.nintendo.com` | Identity, friends and presence for a console, and the Nintendo Account link flow |
| `*.nso.nintendo.net` | OpenPak Chat on HOME (Lhub), membership prompts and optional legacy direct-message routes (`/_openpak/chat/*`) |
| `web-*.znc.srv.nintendo.net`, `api-*.znc.srv.nintendo.net` | Voice-chat lobby page (`/lobby/`) and NEX SmartDeviceVoiceChat API (`/v1/NX/*`) |
| `api.hac.<env>.acbaa.srv.nintendo.net` | Animal Crossing: New Horizons web API (registration, friends, postcards, Dream Islands, Happy Home Network, and resource uploads/downloads) |
| `app.splatoon2.nintendo.net`, `app-dd1.splatoon2.nintendo.net` | Splatoon 2 in-game League Battle Rankings webview (`/in_app/league_match_ranking/`), fed from `switch-nex`'s `/api/v1/league.json` |
| `receive.hac.<env>.er.srv.nintendo.net` | Console error reports, forwarded to the website |
| `news-lp1.pokemon-home.com` | Local Scarlet and Violet news page for GET and HEAD. Shows an empty bulletin in English and Brazilian Portuguese. Other Pokémon HOME hosts are unaffected. |
| Game API, `:20070` by default (`NX_API_ADDR`) | Internal HTTP for Photon, the emulator, registered recomp clients (`/internal/switch/recomp/id-token`, `/internal/switch/recomp/presence`, `/internal/switch/tls-pins`), and rig tooling; consoles never reach it |

Linked game logins (`POST /1.0.0/login` with `appAuthNToken`) return
`summary.nintendo.hasMembership: true` so the Switch can read the online
licence immediately. This uses the same membership policy as the account
profile and membership endpoints. No configuration change is needed.

## Run

```sh
go build -o nx-baas .
NX_SHOP_URL=... NX_PENNE_URL=... NX_PCTL_URL=... ./nx-baas
```

The process exits at startup, naming the variable, if one of the three required URLs is unset.
Every other variable is in [deploy.md](docs/deploy.md).

## Docs

- [Protocol](docs/protocol.md)
- [Deploy](docs/deploy.md)
- [Animal Crossing departure contract](docs/acbaa-flight-20261013.md)
- [Archived Ryujinx visit-flow review (2026-10-13)](docs/acnh-archived-client-review.md)
- [The account config carries the online licence](docs/accounts-config-online-license.md)
- [The vphyms account read is a payload envelope, not a 404](docs/accounts-vphyms-payload.md)
- [Proving a real console's BAAS id token](docs/console-id-token.md)
- [Firmware 22.5.0 follow-up: notifications and the eShop, 2026-09-12](docs/firmware-22.5.0-followup-2026-09-12.md)
- [Native online-play invitations (`app.lp1.five.nintendo.net`)](docs/invitations.md)
- [Native OpenPak store: implementation notes and review handoff (workstream D)](docs/native-shop.md)
- [Open questions](docs/open-questions.md)
- [The Penne frontline connection is held open](docs/penne-frontline.md)
- [Why a kind-1 message is acked and then dropped (2026-09-20)](docs/penne-message-delivery-2026-09-20.md)
- [Penne frontline protocol specification (minimum supported), v1](docs/penne-protocol.md)
- [Penne record delivery: what the console actually accepts (2026-09-16)](docs/penne-record-shape-2026-09-16.md)
- [Splitting nx-baas into services](docs/service-split.md)
- [Switch adapter social & presence contracts, v1](docs/social-presence-contracts-v1.md)
- [Store admin internal API (contract v1)](docs/store-admin-api.md)
- [T17BE: Team17's backend, and what Moving Out 2 actually asks for](docs/t17-backend.md)
- [The vermillion device id](docs/vermillion-device-id.md)

PRDs: openpak/prds (private)

## Local testing and contributing

Run the clean-checkout check without owner credentials or production access:

```sh
GOWORK=off go vet ./... && GOWORK=off go test -race ./...
```

Tests use value-stripped fixtures and throwaway keys; never commit real console dumps or signing keys.

- **Quickstart & starter tasks:** [Repository quickstarts](https://docs.openpak.org/contributors/quickstarts/) · [Contributor backlog](https://docs.openpak.org/contributors/backlog/) · [Ports](https://docs.openpak.org/contributors/ports/)
- **Owner & triage:** `switch` team · [Issues](https://github.com/openpak/nx-baas/issues) · [CONTRIBUTING.md](https://github.com/openpak/.github/blob/main/CONTRIBUTING.md) · [SECURITY.md](https://github.com/openpak/.github/blob/main/SECURITY.md)

## Licence

AGPL-3.0-only. See [LICENSE](LICENSE).

## Not supported

- Console user transfer (`migration.*`, `transfer.*`): answers 501; no protocol capture exists (openpak/prds#114).
- Mii data is not stored; the Mii picture and the nickname are shared with the account.

### Paired Minecraft discovery trial

The private game API accepts PUT and DELETE at `/internal/minecraft/listing`
with `X-Internal-Key`. A trusted bridge sends `host` and `guest` (16-digit
hex Switch user IDs), `gathering` (the Switch allocation) and `app_field`
(the JSON string from the Switch reservation). Omit `app_field` on DELETE.
Keep the request private. Renew every 15 seconds. The listing expires
after 45 seconds or on process restart. Only the paired guest's friend
list can render it, subject to friendship, privacy, blocks and native
Switch presence. A presence update refreshes only the guest on creation, replacement,
removal or expiry. Renewals create no duplicate event or device claim.
Run `go test . -run TestMinecraftListingPrivate` for visibility and cleanup.

### Switch Community alerts

HOME alerts follow the single verified player without browser setup.
The poller requests a preview only for HOME, and the private socket
receives the server-verified link digest.
With the Community alerts socket enabled, new chat device tokens carry
an optional digest of the current account link. An old or unbound token
still supports ordinary chat. Only a matching live link can return a
Community signal. See [deployment and renewal](docs/deploy.md#optional-switch-community-alert-source).
Run `go test -race ./internal/services -run '^TestCommunityAlerts$'`
to check unlinking, relinking and rotation during a poll.

### Community profile verification

The internal Community resolver cross-checks the signed Switch ID token,
PID projection, active link ID and current account status. It never repairs
links. The resolver accepts the scoped device-account login for
0100000000001048 or a silent HOME grant for the linked player. The HOME
grant requires a current NA access token and the signed ID token must have
a lifetime of at most 900 seconds. Ordinary game metadata and refresh grants
do not authorize HOME Chat. Run
`go test ./internal/services -run 'TestHomeSilentGrantResolvesPlayer|TestMembershipCookieFollowsPlayer'`
to check issuance, profile resolution and player changes.

The fallback membership page uses a separate 15-minute lobby cookie scoped
to `/_openpak/`. Cookie-only requests do not renew it. An invalid credential
or conflicting account header clears the previous player's cookie, including
for subsequent requests without a credential.
The cookie cannot authenticate the internal Community profile endpoint.
Community
separately checks membership, account restrictions and second factors.
Cached tokens from before deployment may require a console restart.

The website can POST a raw Switch ID token (16 KiB maximum) to the
internal game API at `/internal/switch/community-profile` with
`X-Internal-Key`. A configured internal key is required even in insecure
development mode. Only a current active Switch link returns the account
and link IDs for private comparison. This endpoint neither issues nor
stores sessions. Keep request bodies and internal responses out of logs.

### Cross-platform friend requests

Account events refresh the Switch friend list even when only the sender has a linked Switch. Block visibility changes trigger a silent list refresh. A list refresh does not guarantee a native notification.
