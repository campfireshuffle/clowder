# SSH to another machine

`clowder nc` connects stdin and stdout to a share, which is what SSH's `ProxyCommand` wants. No local port is involved.

This example uses two machines in one group, `desk` and `laptop`. `laptop` connects to `desk`.

## 1. Share SSH on desk

desk needs an SSH server: on macOS, turn on Remote Login in System Settings → General → Sharing.

```sh
clowder share ssh 22
```

## 2. Point SSH at it on laptop

In `~/.ssh/config`:

```
Host desk
  ProxyCommand clowder nc desk/ssh
```

Then:

```sh
ssh desk
scp notes.txt desk:
```

SSH still checks desk's host key and your login as usual; clowder only carries the connection.
