# FEDERATION.md

This file documents the federation behavior of FChannel-Server. It is intended to
follow [FEP-67ff](https://codeberg.org/fediverse/fep/src/branch/main/fep/67ff/fep-67ff.md).

The same document is served by the server at:

- `/.well-known/federation`
- `/FEDERATION.md`

## Discovery

FChannel-Server exposes the usual Fediverse discovery endpoints:

| Endpoint | Purpose |
| --- | --- |
| `/.well-known/webfinger` | Maps `acct:board@instance` to an actor IRI. |
| `/.well-known/nodeinfo` | JRD discovery document for NodeInfo 2.0 and 2.1. |
| `/nodeinfo/2.0.json` | NodeInfo 2.0 document. |
| `/nodeinfo/2.1.json` | NodeInfo 2.1 document. |
| `/.well-known/federation` | This federation document, served as `text/markdown`. |

## NodeInfo

The NodeInfo document is intentionally small and conservative:

- `software.name` is the lower-case software identifier: `fchan`.
- `software.version` comes from the optional `instanceversion` config value or
  the `FCHAN_VERSION` environment variable. The default is `0.1.1`.
- `software.repository` and `software.homepage` point at the upstream project.
- `protocols` contains `activitypub`.
- `usage.users` exposes local board counts and recent posting activity:
  - `total`: local boards, excluding the virtual `overboard` view.
  - `activeMonth`: local boards that posted in the last 30 days.
  - `activeHalfyear`: local boards that posted in the last 180 days.
- `usage.localPosts` and `usage.remotePosts` count local and cached remote notes.
- `metadata.node` contains instance name, summary, software version, and feature
  flags for operators and diagnostics tools.
- `metadata.features` advertises implemented federation features and FEPs.

## Actor model

Each board is an ActivityPub actor. Local board actor documents are normally
served as `Group` actors with FEP-1b12 group semantics:

- `id`: `https://instance/board`
- `inbox`: `https://instance/board/inbox`
- `sharedInbox`: `https://instance/inbox`
- `outbox`: `https://instance/board/outbox`
- `followers`: `https://instance/board/followers`
- `following`: `https://instance/board/following`
- `members`: `https://instance/board/members`

Board actor profiles can be updated by an administrator through the moderation
page. FChannel sends a signed `Update` activity whose `object` is the board actor
document when the board summary changes.

Incoming `Update` activities are processed in two ways:

- If the object is a post or note, cached copies of the remote object are refreshed.
- If the object is the sending actor's own actor document, the local cached remote
  actor profile is refreshed without accepting actor updates from a third party.

## Wire dialects

FChannel has two outgoing ActivityPub wire dialects:

1. **Legacy FChannel dialect** for known FChannel peers. This keeps existing
   FChannel-to-FChannel federation compatible.
2. **Standard dialect** for non-FChannel peers when `apstandardformat:true` is set.

Peer software is detected through NodeInfo and cached in the `peer` table. A peer
that sends a JSON-LD array `@context` or plain actor IRIs is also marked as a
standard peer.

When the standard dialect is used, FChannel emits:

- Follow with an object IRI.
- Accept/Reject embedding the original Follow.
- `attributedTo` actor IRIs.
- FEP-1b12 `Announce` rebroadcasts to group followers.
- `Mention` tags and visible mention markup for remote actors.
- FEP-e232 quote `Link` tags for `>>IRI` quote links.
- `Update(actor)` for board profile changes.

## ActivityPub and security

- Signed inbox deliveries include `Digest` and `Signature`.
- Signed GET requests use the Cavage HTTP signature scheme.
- `keyId` values with fragment-suffixed actor URIs, such as
  `.../board#main-key`, are accepted when the key belongs to the actor.
- Redirected outbound deliveries are not followed, avoiding signed request
  re-POSTs to redirected hosts.
- Outbound ActivityPub fetches are hardened against unsafe URLs and oversized
  JSON documents.
- `apdebug:true` logs verbose ActivityPub delivery and verification diagnostics.
- `apallowprivate:true` exists only for local onebox integration tests; production
  deployments should leave private outbound fetches disabled.

## Compatibility status

Implemented:

- WebFinger self links and `application/jrd+json` discovery.
- NodeInfo 2.0 and 2.1 with FEP-0151-oriented metadata.
- HTTP signatures for inbox POSTs and actor fetches.
- Shared inbox at `/inbox`.
- Board inboxes and outboxes.
- Follower, following, outbox, members, and mentions collections.
- Remote post caching and off-board interaction handling.
- FEP-1b12 groups, group rebroadcasts, member discovery, and Announce undo.
- Quote links through AS2 `Link` tags and visible quote markup.
- Actor profile updates through `Update(actor)`.

Known limitations:

- Generated activity IRIs are not served as standalone documents.
- Collection pagination is only partially supported.
- Delivery is best effort with in-process retries and no durable queue.
- Relay protocols and account migration are not implemented.
