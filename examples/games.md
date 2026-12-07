# Play a game hosted on another machine

clowder carries TCP and UDP, so games where you join by typing a server address work. Games that find servers by broadcasting on the local network won't see them, because clowder forwards named ports, not a whole network.

This example uses two machines in one group. `laptop-a` hosts the server, and `laptop-b` joins.

## A UDP game server

```sh
# laptop-a
clowder share --udp game 27015

# laptop-b
clowder connect laptop-a/game 27015
```

In the game, join `127.0.0.1:27015`.

## A TCP game server

```sh
# laptop-a: a Minecraft Java server
clowder share mc 25565

# laptop-b
clowder connect laptop-a/mc 25565
```

In the game, add the server `127.0.0.1:25565`.

## Tips

- Use the game's own port on laptop-b too, so its default address works.
- On the same network, the tunnel goes direct and adds little latency. Across networks it goes direct when NAT traversal works and through a relay when it doesn't; `clowder ls` shows which.
