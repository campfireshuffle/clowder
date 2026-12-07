# Running your own relay

clowder uses DERP relays, the same ones Tailscale and tailcat use. A relay helps machines find each other and carries their traffic when they can't connect directly. It only ever sees encrypted WireGuard packets.

You don't need your own relay. Run one if you want to avoid the public relays' rate limits, or to keep relayed traffic on infrastructure you choose.

## 1. Run derper

Tailscale's [derper](https://github.com/tailscale/tailscale/tree/main/cmd/derper#derp) is the relay server. It needs a hostname with a TLS certificate, which it can get from Let's Encrypt, and TCP port 443 open. UDP port 3478 is optional; it lets machines discover their public addresses for direct connections.

```sh
go install tailscale.com/cmd/derper@latest
derper --hostname=derp.example.com
```

## 2. Publish a DERP map

A DERP map is a JSON file that lists your relays. Serve it over HTTPS from anywhere:

```json
{
  "Regions": {
    "900": {
      "RegionID": 900,
      "RegionCode": "home",
      "RegionName": "Home",
      "Nodes": [{ "Name": "900a", "RegionID": 900, "HostName": "derp.example.com" }]
    }
  }
}
```

## 3. Point clowder at it

On each machine:

```sh
clowder relay https://example.com/derpmap.json
```

clowder fetches the map first and refuses a URL that doesn't serve one, so a typo changes nothing. A change restarts clowder on the new relay.

Each machine picks its nearest region from the map, and its address names that relay. Peers reach it there without fetching the map themselves, so machines on different relays still talk to each other. `clowder relay default` goes back to the public relays.
