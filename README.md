# clowder

A serverless control plane for [tailcat](https://github.com/tailscale/tailcat). Pair your machines once, and they find each other.

Pair two machines with a one-time code. Every machine in the group learns about the new one, and each can share TCP or UDP ports, or Unix sockets, with the rest. There's no account and no coordination server. clowder runs as your user, without root, and leaves your routes and DNS alone.

> [!NOTE]
> clowder is early. Expect rough edges and breaking changes.

## Install

```sh
brew install campfireshuffle/tap/clowder
```

Or `go install github.com/campfireshuffle/clowder@latest`, or a binary from [Releases](https://github.com/campfireshuffle/clowder/releases). clowder runs a small background service (a LaunchAgent on macOS, a systemd user unit on Linux) and starts it when needed.

## Use

```sh
clowder invite               # on one machine, prints a one-time code
clowder join <code>          # on the other, compare the fingerprints, then accept

clowder share web 3000       # offer a port, a host:port or a Unix socket (--udp for UDP)
clowder connect box-a/web    # reach box-a's "web" on 127.0.0.1
clowder ls                   # list machines, links, shares and connections
```

`clowder help <command>` or `clowder <command> --help` explains one command. For tab completion, add `source <(clowder completion bash)` or `source <(clowder completion zsh)` to your shell's startup file, or `clowder completion fish | source` for fish.

`clowder help` lists the rest: `nc`, `remove`, `reset`, `unshare`, `disconnect`, `relay`, `up` and `down`. Each command that changes something says what it did and how to undo it. `unshare` undoes `share`, `disconnect` undoes `connect`, and `reset` takes a machine out of its group, after asking. Then `clowder remove <name>` on another machine drops it from the others' lists.

## The owner key

The first `invite` creates your owner key and shows it once. clowder stores it nowhere, so save it in your password manager. Only `invite` and `remove` need it, on any of your machines. Since no machine holds it, no single machine can change who's in the group.

## Examples

- [Reach Rex on another machine](docs/examples/rex.md)
- [SSH to another machine](docs/examples/ssh.md)
- [Open a web app on another machine](docs/examples/web.md)
- [Play a game hosted on another machine](docs/examples/games.md)

## More

- [ARCHITECTURE.md](ARCHITECTURE.md) explains the owner key, signed records and sync, and how traffic flows.
- [docs/relay.md](docs/relay.md) shows how to run your own relay instead of using tailcat's free public ones.
- [CONTRIBUTING.md](CONTRIBUTING.md) covers building and testing clowder, and the promises every change keeps.

Every member can reach what the others share, so pair only machines you control. Each machine's keys live in its config directory (`~/Library/Application Support/clowder` on macOS, and `$XDG_STATE_HOME/clowder`, by default `~/.local/state/clowder`, on Linux); don't copy it to another machine.

## License

[BSD-3-Clause](LICENSE). clowder isn't affiliated with Tailscale.
