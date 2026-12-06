# clowder

A serverless control plane for [tailcat](https://github.com/tailscale/tailcat): pair your machines once, and they find each other.

Pair two machines with a one-time code. Every machine in the group learns about the new one, and each can share local ports or Unix sockets with the rest.

There's no account and no coordination server. clowder runs as your user, without root, and leaves your routes and DNS alone.

> [!NOTE]
> clowder is under construction. The commands below are the plan, not a release.

## Use

```sh
clowder pair                        # print a one-time code
clowder join <code>                 # run on the other machine

clowder share web 8080              # share a local port
clowder share db /tmp/db.sock       # or a Unix socket
clowder connect laptop web          # reach laptop's "web" on 127.0.0.1

clowder ls                          # machines, and whether each link is direct
clowder remove laptop               # drop a machine from the group
```

## How it works

Each machine runs one tailcat server that admits only machines in its group. Pairing swaps keys over a single-use tunnel. Machines keep a copy of the group and sync it with each other, so pairing with any member reaches all of them.

Traffic is encrypted end to end with WireGuard. It goes direct when NAT traversal works and through a DERP relay when it doesn't.

## Trust

Any member can pair a new machine, and every member can reach what the others share. Pair only machines you control.

## License

[BSD-3-Clause](LICENSE). clowder isn't affiliated with Tailscale.
