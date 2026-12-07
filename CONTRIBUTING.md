# Contributing

Thanks for helping. clowder is small on purpose: membership, discovery and sharing on top of tailcat, and nothing else. Read [ARCHITECTURE.md](ARCHITECTURE.md) first.

## Build and test

You need Go 1.27 or later and the `tailcat` CLI (`brew install tailcat`), which the end-to-end test uses to probe machines directly.

```sh
go build ./...
go vet ./...
go test -race ./...
test/e2e.sh        # several machines on one host over tailcat's public relays, a few minutes
test/mutants.sh    # breaks each promise on purpose; e2e or the unit tests must catch every one
```

Run clowder by hand with its own directory and no background service, so it never touches your real setup:

```sh
CLOWDER_HOME=/tmp/a CLOWDER_NO_SERVICE=1 clowder invite
```

## Promises the code keeps

Every change keeps these true. Each has a test or an e2e check; a change that touches one keeps its test passing and adds a mutant for any new guard.

- **The owner key is never stored.** It isn't written to disk, logs or process arguments. Only `invite` and `remove` use it.
- **Only the owner key changes membership.** A machine is a member only with a certificate signed by the owner key, and a removal signed by it is permanent.
- **Only a machine changes its own card.** A card is accepted only if its own machine signed it, that machine has a valid certificate, and its sequence number is higher than the one held. Signed records travel as their original bytes.
- **A removed machine is refused everywhere, without its cooperation.** Every connection is checked against verified, unremoved cards, and a removal drops the machine's tunnels.
- **An invite works once.** It expires after ten minutes, and the inviter accepts the joiner's fingerprint before anything is signed.
- **Secrets stay private.** No tailcat address, private key or pre-shared key in process arguments or logs; state files are mode 600 in a mode 700 directory.
- **Each peer is dialed with its own client key.** Relays drop one of two connections that share a key.
- **One daemon per config directory.** A second one exits; `down` stops it.
- **A share's target never leaves its machine.** Peers learn only its name, port and protocol.
- **Commands report only what happened.** `connect` claims a local port only once the daemon holds it, and any failure exits non-zero with the reason.

## Rules

- **No compatibility code before 1.0.** No fallbacks, migrations or shims for earlier versions' state or protocol. Assume every machine runs the same version; a format change means `clowder reset`. Version checks that refuse a mismatch are fine.
- **Decide from events, not timing.** No sleeps or retries to paper over ordering; wait for the thing itself.
- **New state needs a lifetime.** Say when it's created, reset, and what invalidates it.
- **Use the platform.** Prefer the standard library and tailcat's documented API over new code.
- **Keep the happy path simple.** `invite`, `join`, `share`, `connect`, `nc`, `ls` and their undos (`unshare`, `disconnect`, `remove`, `reset`) should need no flags in normal use. Small edge cases go to issues first.
- **Smallest change that works.** Prefer deleting code to adding it.

## Docs

README, examples and ARCHITECTURE.md describe what the code does today. Update them in the same change. Use generic names in examples (`laptop-a`, `laptop-b`), and never include real hostnames, addresses, keys or invite codes.

## Commits and pull requests

- Conventional Commits: `feat(scope): summary`, `fix: ...`, `docs: ...`, `test: ...`. Imperative, at most 72 characters.
- The body says what changed for users and why, for readers outside the project.
- Before opening a pull request: `gofmt -l .` prints nothing, and `go vet`, `go test -race`, `test/e2e.sh` and `test/mutants.sh` pass.
