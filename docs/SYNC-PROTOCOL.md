# P2P sync protocol

LowNotes devices synchronize a vault directly over [Iroh](https://www.iroh.computer/) QUIC connections. Every connection is end-to-end encrypted and authenticated by the endpoint's Ed25519 key. Iroh may use relay servers to establish or forward a connection; relays see encrypted traffic only.

Source: `internal/p2p/`, with structural logic in `internal/backend/catalog.go` and `structure.go`.

## Identity and pairing

- Each vault has its own Iroh secret key (its **endpoint id**) and a random 128-bit **pairing token**, both stored in the OS credential store.
- A pair code (`LOWNOTES2_...`) encodes the endpoint ticket (id and addresses), the device name, the pairing token, the vault id and the vault name.
- Pairing:
  1. Device B decodes A's code and connects to A with ALPN `lownotes/sync/2`, sending `PairRequest { token, requester }`.
  2. A accepts the request only if the token matches (constant-time comparison) and the requester's ticket names the same endpoint as the connection (`authenticated_requester`). The user approves on A within 120 seconds.
  3. A replies `PairDecision { accepted, responder }`. Both sides store the other in the vault's peer allowlist.
  4. A rotates its pairing token and publishes a new code, so each code pairs one device.
- Only endpoints in the allowlist can sync. An unknown endpoint may send a single `PairRequest` of at most 16 KiB within 30 seconds; anything else is refused before parsing.

## Framing

Each message is a 4-byte big-endian length followed by a JSON-encoded `Packet`. Paired peers may send packets up to 24 MiB; every read has an idle timeout.

## Protocol versions (ALPN)

| ALPN | Adds | Notes |
| --- | --- | --- |
| `lownotes/sync/5` | Structural catalog (stable identities, durable deletes and moves), identified content and CRDT updates | The only one LowNotes 6 syncs with; LowNotes has it since 0.3.4 |
| `lownotes/sync/4` | Map link operations as JSON | Until 0.5 |
| `lownotes/sync/3` | Immutable image blobs | Until 0.5 |
| `lownotes/sync/2` | Notes; pairing; awareness | LowNotes 6 only pairs with it |

LowNotes 6 needs `/5` on both devices, which LowNotes 0.3.4 and later have. Versions 0.3.4 to 0.5 also fall back to `/4`, `/3` and `/2` between themselves and older ones.

## Full reconciliation

Runs when the app starts, after pairing, on **Sync now** and periodically: every 60 seconds per peer, slowing to every 10 minutes for a peer whose syncs keep exchanging nothing, and backing off up to 15 minutes for an unreachable peer. Local edits and incoming connections restore the one-minute pass.

```mermaid
sequenceDiagram
    participant D as Dialer
    participant S as Server
    D->>S: Catalog (local structural history)
    S->>D: Catalog (merged)
    D->>S: Catalog (after applying, e.g. review copies)
    S->>D: Catalog (final)
    D->>S: Manifest (path → hash, mtime, size)
    loop for each path the server has newer or the dialer lacks
        S->>D: IdentifiedPut / ImagePut / JsonPut
    end
    loop for each path the dialer has newer or the server lacks
        S->>D: Request { path }
        D->>S: IdentifiedPut / ImagePut / JsonPut
    end
    S->>D: Done
```

- Markdown is compared by hash and modification time; CRDT state and sync metadata by hash.
- `IdentifiedPut` carries the stable note identity, so content follows a note through moves and cannot recreate a deleted note at a reused filename.
- Divergent offline edits are both preserved: one stays in the note, the other becomes `name (conflict <hash>).md`.

## Live collaboration

- Editor changes are applied as Yjs updates and broadcast to connected peers as `IdentifiedCrdt { entry_id, note_path, update_base64 }`.
- Cursor and selection presence uses `Awareness { note_path, update }`.
- Live packets reuse one connection per peer and open a new stream per message; the receiver keeps reading streams until the connection is idle for 60 seconds. Older peers close after one packet and the sender reconnects.
- Queued live updates are coalesced: only the newest state and presence per note are sent.
- A peer that receives an update for an unknown identity triggers a full reconciliation.

## Packets

| Packet | Direction | Purpose |
| --- | --- | --- |
| `PairRequest`, `PairDecision` | Pairing | See above |
| `Catalog` | Reconciliation | Structural history |
| `Manifest` | Reconciliation | Files and their hashes |
| `Request`, `Done` | Reconciliation | Ask for a path; end of exchange |
| `IdentifiedPut`, `ImagePut`, `JsonPut` | Reconciliation | File content by kind |
| `IdentifiedCrdt` | Live | Collaborative updates |
| `Awareness` | Live | Presence |
| `Put`, `CrdtUpdate`, `Delete` | Before `/5` | LowNotes 6 does not use them |

## Changing the protocol

- Keep older ALPNs working, or document the minimum compatible version in the README and release notes.
- Add negative tests (unauthorized peer, oversized or malformed packets) next to the existing tests in `internal/p2p`.
