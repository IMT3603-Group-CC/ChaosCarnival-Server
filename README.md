# Chaos Carnival Server

The online server for [Chaos Carnival](https://github.com/IMT3603-Group-CC/ChaosCarnival). With it, friends in
different homes can play together without anyone opening ports on their router.

It does **not** run Unreal. The game still runs on the hosting player's PC, as a listen server, the same as a LAN
game. The server does two jobs:

- **Lists games.** Clicking *Host* (online) creates a session here, and that player is the lobby's leader. Other
  players see it in their list.
- **Relays game traffic.** The host's game keeps a UDP tunnel open to the server. Other players connect their game to
  the server's game port for that session, and the server passes the packets through.

```
Joining player ──UDP──▶ server:<game port 7701-7720> ─┐
                                                       │ relay
Hosting player's PC ◀──UDP tunnel (outbound, :7700)────┘
   └─ in-game tunnel ⇄ 127.0.0.1:7777 (Unreal listen server)
```

## Run it on the homelab (Ubuntu)

Needs Docker with the compose plugin.

```sh
git clone git@github.com:IMT3603-Group-CC/ChaosCarnival-Server.git
cd ChaosCarnival-Server
docker compose up -d --build
curl http://localhost:8080/healthz     # {"sessions":0,"status":"ok"}
```

The container restarts by itself after a crash or reboot. To update: `git pull && docker compose up -d --build`.
Logs: `docker compose logs -f`.

### Open the ports

Players reach the server from the internet, so forward these ports on the homelab's **router** to the server, and
allow them in its firewall:

| Port | Protocol | What |
| --- | --- | --- |
| 8080 | TCP | HTTP API: host, list and close games |
| 7700 | UDP | Tunnel from each host's game |
| 7701–7720 | UDP | One game port per game being hosted (20 at once) |

```sh
sudo ufw allow 8080/tcp
sudo ufw allow 7700:7720/udp
```

Players only connect *to* the server, so no player needs to forward ports.

### Point the game at the server

In the game project, set **Project Settings → Game → Chaos Carnival → Multiplayer → Online → Online Server Address** to
the homelab's public IP or host name (no `http://`). The value is saved in `Config/DefaultGame.ini` as
`OnlineServerAddress`. If the home IP changes now and then, use a dynamic DNS name such as DuckDNS.

For a single run, start the game with `-OnlineServer=host[:apiport]`.

## Configuration

Set these in a `.env` file next to `compose.yaml` (copy `.env.example`). Open the same ports on the router.

| Variable | Default | Meaning |
| --- | --- | --- |
| `HTTP_PORT` | `8080` | HTTP API port (TCP) |
| `TUNNEL_PORT` | `7700` | Port hosts' games tunnel to (UDP) |
| `GAME_PORTS` | `7701-7720` | Game ports, one per game hosted at the same time (UDP) |
| `SESSION_TIMEOUT` | `30s` | A game is removed when its host has not been heard from for this long |
| `CLIENT_TIMEOUT` | `60s` | A player is forgotten after this long without sending anything |
| `MAX_SESSIONS_PER_IP` | `3` | Most games one address may host at once |
| `TRUST_PROXY` | `false` | Use `X-Forwarded-For` for the caller's address (only behind a reverse proxy) |
| `BIND_HOST` | all addresses | Address to listen on |

The compose file uses `network_mode: host`. Players' real addresses reach the relay, and the range of UDP ports needs
no port mapping. This works on Linux. Docker Desktop (macOS and Windows) can't use host networking, so run the image
with port mappings there instead:

```sh
docker build -t chaoscarnival-server .
docker run --rm -p 8080:8080 -p 7700:7700/udp -p 7701-7720:7701-7720/udp chaoscarnival-server
```

## Testing online play on one computer

1. Start the server as above (Docker Desktop with port mappings, or `go run ./cmd/server`).
2. Start two copies of the game with `-game -OnlineServer=127.0.0.1`.
3. In the first, open the console and run `online.host`. Or tick **Online** on the LAN screen and click **Host**.
4. In the second, run `online.find`, then `online.join 0`.

`online.*` console commands: `online.host`, `online.find`, `online.join <n>`. The `lan.*` commands still work for
LAN games.

## HTTP API

| Request | Body | Answer |
| --- | --- | --- |
| `POST /v1/sessions` | `{"name","version","maxPlayers"}` | `201 {"session":{…},"hostToken","tunnelPort"}` |
| `GET /v1/sessions?version=V` | | `{"sessions":[{"id","name","version","players","maxPlayers","open","gamePort"}]}` |
| `PATCH /v1/sessions/{id}` | `{"players"?, "open"?}`, `Authorization: Bearer <hostToken>` | `{"session":{…}}` |
| `DELETE /v1/sessions/{id}` | `Authorization: Bearer <hostToken>` | `204` |
| `GET /healthz` | | `{"status":"ok","sessions":n}` |

Games are only listed once the host's tunnel has registered, while they are open (the lobby), and only for the same
game version. The version is **Project Settings → Project → Description → Project Version**, so bump it when builds
stop being compatible. `open:false` hides a game once it has started, but its traffic keeps being relayed.

## Tunnel protocol

These are UDP frames on `TUNNEL_PORT`. Each one starts with `CCR1` and a type byte, and numbers are big-endian. The
same format is in `internal/protocol` and in the game's `FRelayHostTunnel`.

| Type | Direction | Contents |
| --- | --- | --- |
| `0x01` REGISTER | host → relay | host token. Sent every 5 s, and it also keeps the game alive |
| `0x02` REGISTER_OK | relay → host | |
| `0x03` DATA | both | client id (u32), game packet |
| `0x04` CLIENT_GONE | relay → host | client id (u32) |
| `0x05` REJECTED | relay → host | the token names no game. The host goes back to the menu |

## Development

```sh
go test -race ./...
go run ./cmd/server
```

The server uses only the Go standard library. Sessions are kept in memory, so restarting the server ends every
game that is being hosted.
