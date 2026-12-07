# Architecture

clowder turns your machines into a group that can reach each other's ports and sockets. It adds membership, discovery and sharing on top of [tailcat](https://github.com/tailscale/tailcat), which provides the encrypted tunnels.

## The model

- **The owner key is the group.** Only the owner key can add or remove machines. No machine stores it. You keep it in a password manager and paste it when you run `invite` or `remove`.
- **Each machine has its own keys.** A signing key proves which machine it is. Its tailcat key gives it an address. Its client keys dial peers, one per peer.
- **A certificate makes a machine a member.** The owner key signs "this machine belongs to the group". Every machine checks certificates against the group's public owner key.
- **Members are equal.** Any member can sync with, connect to, and share with any other. Membership is the only thing the owner key decides.

```mermaid
flowchart TB
    owner["Owner key<br/>(kept in your password manager,<br/>never stored on a machine)"]
    subgraph group["Group: machines whose certificates verify against the owner public key"]
        la["box-a<br/>signing key · tailcat key · client keys"]
        lb["box-b<br/>signing key · tailcat key · client keys"]
        lc["box-c<br/>signing key · tailcat key · client keys"]
    end
    owner -- "signs certificate" --> la
    owner -- "signs certificate" --> lb
    owner -- "signs certificate" --> lc
    la <-- "sync, connect, share" --> lb
    lb <-- "sync, connect, share" --> lc
    lc <-- "sync, connect, share" --> la
```

## Records

Everything machines tell each other is a signed record, passed along as the original bytes. A machine that doesn't understand a newer field still forwards it intact, and the signature still verifies.

| Record | Signed by | Says |
|---|---|---|
| Card | the machine itself | its name, tailcat address, client keys and shares, with a sequence number |
| Certificate | the owner key | this machine belongs to the group |
| Removal | the owner key | this machine no longer belongs to the group |

A machine accepts a card only if its signature verifies, its certificate verifies, and its sequence number is higher than the one it holds. A removal is permanent. When a machine hears of one, it also drops its own connections to the removed machine.

## Joining

An invite code is a temporary tailcat address. It works for one join and expires after ten minutes. Both machines show the joiner's fingerprint, and the inviter accepts it before signing anything. A joiner keeps its name unless a current member already has it; then it takes the next free one, such as `box-c-2`, and both machines print the name it got.

```mermaid
sequenceDiagram
    actor You
    participant I as Inviting machine
    participant J as Joining machine
    You->>I: clowder invite (paste owner key)
    I-->>You: one-time code
    You->>J: clowder join <code>
    J->>I: card signed by J
    I-->>You: "box-c (4KQ2-...) wants to join. Accept?"
    J-->>You: same fingerprint
    You->>I: y
    I->>I: owner key signs J's certificate
    I->>J: certificate + the group's records
    Note over I,J: the code stops working. Sync spreads J to every member.
```

## Sync

Members swap records over the tunnel on a fixed control port. A machine that hears something new passes it on at its next sync, so news reaches every member through any path. Each machine checks every connection, and admits a caller only if it holds a client key listed on a verified, unremoved card.

## Sharing and connecting

A share is a local port, `host:port` or Unix socket that a machine offers on a tunnel port, over TCP or UDP. Its target never leaves the machine; peers only learn its name, port and protocol. `connect` listens on 127.0.0.1 and carries each connection through the tunnel. `nc` does the same over stdin and stdout, for SSH's `ProxyCommand`.

```mermaid
flowchart LR
    app["app on box-a<br/>(browser, ssh, game)"] --> local["127.0.0.1:N<br/>(clowder connect)"]
    local --> tunnel["WireGuard tunnel<br/>direct, or through a relay"]
    tunnel --> check{"box-b checks the caller:<br/>verified card,<br/>not removed?"}
    check -- yes --> target["share target on box-b<br/>port, host:port or socket"]
    check -- no --> refuse["refused"]
```

## Removing a machine

```mermaid
sequenceDiagram
    actor You
    participant M as Any of your machines
    participant P as Every other member
    participant S as Removed machine
    You->>M: clowder remove box-c (paste owner key)
    M->>M: owner key signs the removal
    M->>P: removal record (sync)
    P->>P: refuse box-c's keys, drop its tunnels
    S--xP: connections refused
    Note over S: it never had the owner key, so it can't add or remove anyone
```

## Relays

tailcat uses DERP relays to bootstrap every tunnel and to carry traffic when machines can't connect directly. Each machine picks a relay region, and its address names that relay. Peers dial it there without needing the relay list, so machines on different relays still reach each other. By default clowder uses tailcat's public relays; [docs/relay.md](docs/relay.md) explains how to run your own. A relay sees encrypted packets only, plus which keys talk to each other and how much.

## Processes and files

One daemon runs per machine as your user, under launchd on macOS or a systemd user unit on Linux. `clowder up` writes the service definition for the current binary and restarts the daemon, so an upgrade takes over at once. On Linux, a Homebrew install's unit runs the stable `<prefix>/bin/clowder` rather than the versioned Cellar path. The CLI and the daemon share a config directory: `~/Library/Application Support/clowder` on macOS, and `$XDG_STATE_HOME/clowder` (by default `~/.local/state/clowder`) on Linux. The CLI changes state, and the daemon reloads it and reports back through a status file.

```mermaid
flowchart LR
    cli["clowder CLI"] -- "writes (file lock)" --> state[("state.json<br/>keys and records, mode 600")]
    daemon["clowder daemon"] -- "reads, merges synced records" --> state
    daemon -- writes --> status[("status.json<br/>peers, listeners")]
    cli -- reads --> status
    daemon <-- "tailcat tunnels" --> peers["other members"]
```

## What clowder doesn't do

- It doesn't create a network adapter, change routes or DNS, or need root. Only the ports you share are reachable.
- It doesn't carry broadcast or multicast, so games that find servers that way need a helper.
- Machines in a group trust each other fully. Sharing with friends, who are other groups, is planned. A share will name which friends may use it.
