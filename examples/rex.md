# Reach Rex on another machine

[Rex](https://www.superlogical.com/rex) runs a server on each machine that listens on a Unix socket. clowder can share that socket, so Rex on one of your machines can open the sessions of another, with no SSH or VPN in between.

This example uses two machines in one group, `laptop-a` and `laptop-b`. `laptop-b` opens `laptop-a`'s sessions.

## 1. Share the Rex socket on laptop-a

Find the socket:

```sh
rex server status | grep endpoint
# endpoint: unix:///Users/you/Library/Application%20Support/rex/server.sock
```

Share it, with the path decoded:

```sh
clowder share rex "$HOME/Library/Application Support/rex/server.sock"
```

## 2. Connect from laptop-b

Pick a local port you'll recognize:

```sh
clowder connect laptop-a/rex 7400
# laptop-a/rex is on 127.0.0.1:7400.
rex -S 127.0.0.1:7400 ls
```

clowder saves the port, so it stays the same across restarts of either machine.

## 3. Add laptop-a as a host

From the command line:

```sh
rex hosts add laptop-a 127.0.0.1:7400
rex -S laptop-a ls
```

Or in the Rex app: Settings → Remote Hosts → Add Remote Host, with `127.0.0.1:7400` as the URL.

## Both ways

Run the same two steps the other way round: `share` on laptop-b, then `connect laptop-b/rex 7401` on laptop-a.

## Notes

- Anyone who can open `127.0.0.1:7400` on laptop-b gets laptop-a's Rex, as you. On a machine you share with other people, keep that in mind.
- If laptop-a restarts, laptop-b reconnects on its own within about 15 seconds.
- `clowder ls` shows each connection's local port.
