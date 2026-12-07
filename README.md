# clowder

A serverless control plane for [tailcat](https://github.com/tailscale/tailcat): pair your machines once, and they find each other.

Pair two machines with a one-time code. Every machine in the group learns about the new one, and each can share local TCP or UDP ports, or Unix sockets, with the rest.

There's no account and no coordination server. clowder runs as your user, without root, and leaves your routes and DNS alone.

> [!NOTE]
> clowder is early. Expect rough edges and breaking changes. A machine set up with an earlier version asks you to run `clowder reset` and join again.

## Install

```sh
go install github.com/campfireshuffle/clowder@latest
```

clowder runs a small background service: a LaunchAgent on macOS, a systemd user unit on Linux. `invite`, `join`, `share` and `connect` start it when needed.

## Use

```sh
clowder invite                  # print a one-time code
clowder join <code>             # run on the other machine

clowder share web 8080          # share a local port
clowder share db /tmp/db.sock   # or a Unix socket, or a host:port
clowder share --udp game 27015  # or a UDP port
clowder connect laptop/web      # reach laptop's "web" on a local port
clowder nc laptop/ssh           # connect stdin and stdout to a TCP share

clowder ls                      # machines, links, shares and connections
clowder remove laptop           # drop a machine from the group
clowder reset                   # leave the group and start fresh
```

`unshare` and `disconnect` undo `share` and `connect`. `up` and `down` start and stop the service.

`connect` listens on a TCP port for a TCP share and on a UDP port for a UDP share.

`nc` suits ssh's `ProxyCommand`. Share the SSH port on one machine (`clowder share ssh 22`), then add this to `~/.ssh/config` on the others:

```
Host laptop
  ProxyCommand clowder nc laptop/ssh
```

`ssh laptop` then reaches laptop through the group.

A machine already in a group can't join another one. `clowder reset` stops the service and gives the machine a new identity in no group; a removed machine runs it before it joins again.

## The owner key

The first `clowder invite` on a new machine creates your owner key and shows it once. clowder stores it nowhere, so save it in your password manager. `invite` and `remove` ask for it on any of your machines; `--owner-key-stdin` reads it from stdin instead, with invite's answer on the next line.

A stolen machine can't add or remove machines without the key. Remove it from another machine, and the rest of the group refuses it.

## Examples

- [Reach Rex on another machine](examples/rex.md)

## How it works

A group belongs to one person and holds that person's machines. Every machine has its own signing key, and its ID is that key. Your owner key certifies each machine as yours. Machines hold only its public half.

Each machine runs one tailcat server that admits only machines in its group. An invite code is a temporary tailcat address: it works for one join, then expires. Joining swaps cards over that tunnel. Both machines show the joiner's fingerprint, and once you accept on the inviting machine, the owner key certifies the new one.

A card holds a machine's name, address, shares and the keys it dials with: one for each peer, so there's no fixed limit on the group's size. Each machine signs its own card and numbers each new version. Members keep a copy of the group and sync it with each other, so a machine that joins any member reaches all of them. A machine takes a card only if its own machine signed it, the owner key certified that machine, and it is newer than the copy held. Nobody can change another machine's card, and a card from a newer clowder passes through an older one intact.

A removal is signed by the owner key and is permanent. It spreads the same way, and each machine refuses the removed one's keys and drops its tunnels as soon as it hears. A share's address on this machine never leaves it; the others see only its name and protocol.

Traffic is encrypted end to end with WireGuard. It goes direct when NAT traversal works and through a relay when it doesn't.

## Relays

By default clowder uses tailcat's public relays, which are free and rate limited. To use your own, see [docs/relay.md](docs/relay.md).

## Trust

Anyone with the owner key can invite a new machine or remove one, from any member. Every member can reach what the others share. Pair only machines you control.

Each machine's keys live in its config directory (`~/Library/Application Support/clowder` on macOS, `~/.config/clowder` on Linux). Don't copy that directory to another machine: two machines with one identity will fight.

## License

[BSD-3-Clause](LICENSE). clowder isn't affiliated with Tailscale.
