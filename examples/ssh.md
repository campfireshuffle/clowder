# SSH to another machine

`clowder nc` connects stdin and stdout to a share, which is what SSH's `ProxyCommand` wants. No local port is involved.

This example uses two machines in one group, `laptop-a` and `laptop-b`. `laptop-b` connects to `laptop-a`.

## 1. Share SSH on laptop-a

laptop-a needs an SSH server: on macOS, turn on Remote Login in System Settings → General → Sharing.

```sh
clowder share ssh 22
```

## 2. Point SSH at it on laptop-b

In `~/.ssh/config`:

```
Host laptop-a
  ProxyCommand clowder nc laptop-a/ssh
```

Then:

```sh
ssh laptop-a
scp notes.txt laptop-a:
```

SSH still checks laptop-a's host key and your login as usual; clowder only carries the connection.
