# SSH to another machine

`clowder nc` connects stdin and stdout to a share, which is what SSH's `ProxyCommand` wants. It needs no local port.

This example uses two machines in one group, `box-a` and `box-b`. `box-b` connects to `box-a`.

## 1. Share SSH on box-a

box-a needs an SSH server. On macOS, turn on Remote Login in System Settings → General → Sharing.

```sh
clowder share ssh 22
```

## 2. Point SSH at it on box-b

In `~/.ssh/config`:

```
Host box-a
  ProxyCommand clowder nc box-a/ssh
```

Then:

```sh
ssh box-a
scp notes.txt box-a:
```

SSH still checks box-a's host key and your login as usual; clowder only carries the connection.
