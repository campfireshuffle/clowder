# Play a game hosted on another machine

clowder carries TCP and UDP, so games where you join by typing a server address work. Games that find servers by broadcasting on the local network don't see them: clowder forwards named ports, not a whole network.

This example uses two machines in one group. `desk` hosts the server, and `laptop` joins.

## A UDP game server

```sh
# desk
clowder share --udp game 27015

# laptop
clowder connect desk/game 27015
```

In the game, join `127.0.0.1:27015`.

## A TCP game server

```sh
# desk: a Minecraft Java server
clowder share mc 25565

# laptop
clowder connect desk/mc 25565
```

In the game, add the server `127.0.0.1:25565`.

## Tips

- Use the game's own port on laptop too, so its default address works.
- On the same network, the tunnel goes direct and adds little latency. Across networks it goes direct when NAT traversal works and through a relay when it doesn't; `clowder ls` shows which.
