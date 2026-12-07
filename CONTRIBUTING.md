# Contributing

Thanks for helping. clowder is small on purpose. It adds membership, discovery and sharing on top of tailcat, and nothing else. Read [ARCHITECTURE.md](ARCHITECTURE.md) first.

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
- **Only a machine changes its own card.** A machine accepts a card only if the card's own machine signed it, that machine holds a valid certificate, and its sequence number is higher than the one already held. Signed records travel as their original bytes.
- **Every member refuses a removed machine, without its cooperation.** Each machine checks every connection against verified, unremoved cards, and drops a removed machine's tunnels as soon as it hears of the removal.
- **An invite works once.** It expires after ten minutes, and the inviter accepts the joiner's fingerprint before the owner key signs anything.
- **Secrets stay private.** Process arguments and logs never contain a tailcat address, private key or pre-shared key, and state files are mode 600 in a mode 700 directory.
- **A machine dials each peer with its own client key.** A relay drops one of two connections that share a key.
- **Each config directory runs one daemon.** A second daemon exits at once, and `down` stops the running one.
- **A share's target never leaves its machine.** Peers learn only its name, port and protocol.
- **Commands report only what happened.** `connect` claims a local port only once the daemon holds it, and any failure exits non-zero with the reason. Every command that changes something prints one line that says what it did. Undoing something that isn't there succeeds and says there was nothing to do.

## Rules

- **Don't write compatibility code before 1.0.** Don't add fallbacks, migrations or shims for earlier versions' state or protocol. Assume every machine runs the same version; a format change means `clowder reset`. Version checks that refuse a mismatch are fine.
- **Decide from events, not timing.** Don't add sleeps or retries to paper over ordering; wait for the event itself.
- **Give new state a lifetime.** Say when it's created and reset, and what invalidates it.
- **Use the platform.** Prefer the standard library and tailcat's documented API over new code.
- **Keep the happy path simple.** `invite`, `join`, `share`, `connect`, `nc`, `ls` and their undos (`unshare`, `disconnect`, `remove`, `reset`) should need no flags in normal use. Small edge cases go to issues first.
- **Make the smallest change that works.** Prefer deleting code to adding it.

## Docs

README, examples and ARCHITECTURE.md describe what the code does today. Update them in the same change. Use generic names in examples (`box-a`, `box-b`), and never include real hostnames, addresses, keys or invite codes.

## Commits and pull requests

- Use Conventional Commits, such as `feat(scope): summary`, `fix: ...`, `docs: ...` or `test: ...`. Write the summary in the imperative, in at most 72 characters.
- The body says what changed for users and why, for readers outside the project.
- Before opening a pull request: `gofmt -l .` prints nothing, and `go vet`, `go test -race`, `test/e2e.sh` and `test/mutants.sh` pass.
