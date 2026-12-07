#!/usr/bin/env bash
# End-to-end check: three clowder machines on one host, each with its own
# CLOWDER_HOME, over tailcat's public relays.
#
#   test/e2e.sh            build and run
#   KEEP=1 test/e2e.sh     leave the machines running and print their homes
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/clowder-e2e.XXXXXX")
bin="$work/clowder"
pids=()
pass=0

cleanup() {
	for h in "$work"/a "$work"/b "$work"/c "$work"/d; do
		[ -d "$h" ] && CLOWDER_HOME=$h CLOWDER_NO_SERVICE=1 "$bin" down >/dev/null 2>&1 || true
	done
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	if [ -z "${KEEP:-}" ]; then rm -rf "$work"; else echo "kept $work"; fi
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; for h in a b c; do echo "--- $h" >&2; tail -5 "$work/$h/daemon.log" >&2 2>/dev/null || true; done; exit 1; }
ok() { echo "ok: $*"; pass=$((pass + 1)); }
cw() { local h=$1; shift; CLOWDER_HOME="$work/$h" CLOWDER_NO_SERVICE=1 "$bin" "$@"; }

# wait_for <seconds> <description> <command...>
wait_for() {
	local secs=$1 what=$2; shift 2
	for _ in $(seq "$secs"); do
		if "$@" >/dev/null 2>&1; then return 0; fi
		sleep 1
	done
	fail "$what (after ${secs}s)"
}

# pair <inviter> <joiner> [answer]: the inviter gets the owner key, once
# there is one, and the answer to "Accept?" on stdin. The first invite makes
# the key and prints it; it is kept in $work/owner.key for later invites.
pair() {
	local out="$work/invite-$1-$2" answer=${3:-y} input
	input=$(if [ -s "$work/owner.key" ]; then cat "$work/owner.key"; fi; echo "$answer")
	printf '%s\n' "$input" | cw "$1" invite --owner-key-stdin >"$out" 2>&1 &
	local inv=$!
	wait_for 60 "$1 printed an invite code" grep -q 'clowder join' "$out"
	if [ ! -s "$work/owner.key" ]; then
		grep -o 'owner:[A-Za-z0-9_-]*' "$out" >"$work/owner.key" || fail "$1's first invite printed no owner key"
	fi
	local code
	code=$(grep -o 'clowder join [^ ]*' "$out" | cut -d' ' -f3)
	cw "$2" join "$code" >"$work/join-$1-$2" 2>&1 || { [ "$answer" != y ] || fail "$2 joined $1: $(cat "$work/join-$1-$2")"; }
	local fp
	fp=$(grep -o 'fingerprint [A-Z2-7-]*' "$work/join-$1-$2" | head -1)
	grep -q "$fp" "$out" || fail "$1 didn't show $2's fingerprint ($fp)"
	if [ "$answer" = y ]; then
		wait "$inv" || fail "$1's invite finished"
	else
		! wait "$inv" || fail "$1's invite succeeded after declining"
	fi
}

# Capture before grepping: grep -q exits early, and pipefail counts the
# broken pipe as a failure.
knows() { local out; out=$(cw "$1" ls) && grep -q "^$2 " <<<"$out"; }
http_ok() { [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "http://127.0.0.1:$1/")" = 200 ]; }
http_down() { ! http_ok "$1"; }
# daemons <home> counts the daemon processes running for that home.
daemons() {
	ps eww -axo command= | grep -F "$bin daemon" | grep -c "CLOWDER_HOME=$work/$1\( \|\$\)" || true
}
# addr <home> <machine> prints the address that home holds for the machine.
addr() {
	python3 - "$work/$1/state.json" "$2" <<'EOF'
import base64, json, sys
s = json.load(open(sys.argv[1]))
cards = [json.loads(base64.b64decode(c["body"])) for c in s["cards"].values()]
print(next(m["addr"] for m in cards if m["name"] == sys.argv[2]))
EOF
}

(cd "$root" && go build -o "$bin" .)
mkdir -p "$work/a" "$work/b" "$work/c" "$work/www"
# Name each machine a, b or c so the checks can refer to it.
for h in a b c; do CLOWDER_NAME=$h cw "$h" ls >/dev/null; done

# 1. a invites b. a's first invite makes the owner key; both sides show b's
# fingerprint, and a accepts.
pair a b
knows a b || fail "a lists b"
knows b a || fail "b lists a"
ok "pairing: a and b list each other"

# 1b. The owner key: invite and remove need it, a wrong one fails, and it
# never reaches a file or process arguments.
if cw b invite </dev/null >"$work/nokey" 2>&1; then fail "invite ran without the owner key"; fi
grep -q 'owner key' "$work/nokey" || fail "invite without the key didn't say why: $(cat "$work/nokey")"
if echo 'owner:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' | cw b invite --owner-key-stdin >"$work/badkey" 2>&1; then fail "invite took a wrong owner key"; fi
grep -q "isn't this group's owner key" "$work/badkey" || fail "a wrong key didn't fail clearly: $(cat "$work/badkey")"
if cw b remove a </dev/null >/dev/null 2>&1; then fail "remove ran without the owner key"; fi
key=$(cat "$work/owner.key")
seed=$(python3 -c 'import base64,sys; print(base64.b64encode(base64.urlsafe_b64decode(sys.argv[1][6:]+"=")).decode())' "$key")
if grep -rqsF -e "${key#owner:}" -e "$seed" "$work/a" "$work/b"; then fail "the owner key is in a file"; fi
ok "owner key: invite and remove need it; a wrong one fails; no file holds it"

# 1c. c's join is declined: c learns so, and nothing is added.
pair a c n
grep -q 'declined' "$work/join-a-c" || fail "c wasn't told a declined: $(cat "$work/join-a-c")"
if knows a c; then fail "a lists c after declining it"; fi
ok "declined join: c is told, and a adds nothing"

# 2. b invites c, and a finds out about c without pairing with it.
pair b c
knows c a || fail "c learned about a from b"
wait_for 60 "a discovered c through b" knows a c
ok "discovery: a learned about c through b"

# 3. a shares a web server, and c reaches it.
echo hello >"$work/www/index.html"
python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$work/www" >"$work/www.log" 2>&1 &
pids+=($!)
wait_for 10 "the web server started" grep -q 'Serving HTTP' "$work/www.log"
web=$(grep -o 'port [0-9]*' "$work/www.log" | head -1 | cut -d' ' -f2)
cw a share web "$web" >/dev/null
wait_for 60 "c saw a's share" sh -c "CLOWDER_HOME=$work/c '$bin' ls | grep -q '^a .*web'"
port=$(cw c connect a/web | grep -o '127.0.0.1:[0-9]*' | cut -d: -f2)
wait_for 60 "c reached a/web on 127.0.0.1:$port" http_ok "$port"
ok "share and connect: c fetched a/web through the tunnel"

# 3a. Connecting again keeps the port; sharing a name again replaces it and
# says so; undoing what isn't there succeeds; this machine's name is known.
out=$(cw c connect a/web) || fail "c connected to a/web again"
grep -q "already on 127.0.0.1:$port" <<<"$out" || fail "connecting again moved a/web: $out"
http_ok "$port" || fail "c lost a/web after connecting again"
cw a share tmp 1 >/dev/null || fail "a shared tmp"
out=$(cw a share tmp 2) || fail "a shared tmp again"
[ "$out" = "Replaced tmp (was 1)." ] || fail "sharing tmp again said: $out"
out=$(cw a unshare tmp) && [ "$out" = "Stopped sharing tmp." ] || fail "unshare said: $out"
out=$(cw a unshare tmp) && grep -q 'nothing to do' <<<"$out" || fail "a second unshare said: $out"
out=$(cw c disconnect a/nope) && grep -q 'nothing to do' <<<"$out" || fail "disconnecting nothing said: $out"
if cw a connect a/web >/dev/null 2>"$work/self"; then fail "a connected to itself"; fi
grep -q 'a is this machine' "$work/self" || fail "connecting to this machine said: $(cat "$work/self")"
ok "repeats: connect keeps its port, share replaces, undoing nothing succeeds"

# 3a'. Help works for every command, and completion lists c's shares to
# reach and connections to drop, from the state alone.
for cmd in share connect reset relay; do
	cw c "$cmd" --help | grep -q "^Usage: clowder $cmd" || fail "clowder $cmd --help"
done
grep -qx 'a/web' <<<"$(cw c __complete connect '')" || fail "completion didn't offer a/web to connect"
grep -qx 'a/web' <<<"$(cw c __complete disconnect '')" || fail "completion didn't offer a/web to disconnect"
ok "help and completion: every command explains itself; completion offers a/web"

# 3b. Connecting to a port another process holds fails and claims nothing,
# and c's working connection to a/web stays.
python3 -u -c 'import socket, time
s = socket.socket(); s.bind(("127.0.0.1", 0)); s.listen()
print(s.getsockname()[1], flush=True); time.sleep(600)' >"$work/held" &
pids+=($!)
wait_for 10 "a helper held a port" test -s "$work/held"
held=$(cat "$work/held")
if cw c connect a/web "$held" >/dev/null 2>"$work/held.err"; then fail "connect to held port $held succeeded"; fi
grep -q 'in use' "$work/held.err" || fail "connect didn't say why: $(cat "$work/held.err")"
out=$(cw c ls)
if grep -q "127.0.0.1:$held" <<<"$out"; then fail "ls claims 127.0.0.1:$held"; fi
lists_web() { local out; out=$(cw c ls) && grep -q "^a/web .*127.0.0.1:$port\$" <<<"$out"; }
wait_for 30 "c lists a/web on 127.0.0.1:$port again" lists_web
wait_for 30 "c still reaches a/web on 127.0.0.1:$port" http_ok "$port"
ok "connect to a held port: non-zero exit, nothing claimed, old connection kept"

# 3c. a restarts, and c reaches a/web again without restarting itself.
# The restarted a has forgotten c's client, so c must introduce itself again.
cw a down >/dev/null || fail "a went down"
wait_for 30 "c lost a/web while a was down" http_down "$port"
cw a up >/dev/null || fail "a came back up"
# Bound by the clock, not attempts: each failed fetch can take its full timeout.
deadline=$((SECONDS + 60))
until http_ok "$port"; do
	[ "$SECONDS" -lt "$deadline" ] || fail "c reached a/web again after a restarted (after 60s)"
	sleep 1
done
ok "restart: c reached a/web again after a restarted"

# 3d. a shares a UDP echo server, and c reaches it.
python3 -u - >"$work/udp.log" 2>&1 <<'EOF' &
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(("127.0.0.1", 0))
print("port", s.getsockname()[1], flush=True)
while True:
    data, src = s.recvfrom(65535)
    s.sendto(b"echo " + data, src)
EOF
pids+=($!)
wait_for 10 "the UDP server started" grep -q '^port' "$work/udp.log"
cw a share --udp game "$(cut -d' ' -f2 "$work/udp.log")" >/dev/null
wait_for 60 "c saw a's UDP share" sh -c "CLOWDER_HOME=$work/c '$bin' ls | grep -q '^a .*game'"
uport=$(cw c connect a/game | grep -o '127.0.0.1:[0-9]*' | cut -d: -f2)
udp_ok() {
	python3 - "$uport" <<'EOF'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(2)
s.sendto(b"ping", ("127.0.0.1", int(sys.argv[1])))
sys.exit(0 if s.recvfrom(65535)[0] == b"echo ping" else 1)
EOF
}
wait_for 60 "c's datagram came back from a/game" udp_ok
ok "UDP share: c's datagram went to a/game and back"

# 3e. c reaches a/web through clowder nc, as ssh's ProxyCommand would.
nc_ok() { local out; out=$(printf 'GET / HTTP/1.0\r\n\r\n' | cw c nc a/web 2>/dev/null) && grep -q '200 OK' <<<"$out"; }
wait_for 30 "c fetched a/web through clowder nc" nc_ok
ok "nc: c fetched a/web over stdin and stdout"

# 4. Secrets stay out of process arguments and other users' reach.
if ps -axo args | grep -F "$work" | grep -q 'tc[A-Za-z0-9_-]\{40,\}'; then fail "an address appeared in process arguments"; fi
if ps -axo args | grep -qF "${key#owner:}"; then fail "the owner key appeared in process arguments"; fi
for h in a b c; do
	mode=$(stat -f '%Lp' "$work/$h/state.json" 2>/dev/null || stat -c '%a' "$work/$h/state.json")
	[ "$mode" = 600 ] || fail "$h/state.json is mode $mode"
done
ok "secrets: no address in process arguments; state is mode 600"

# 5. b removes c, and a refuses c from then on. The probe dials a directly
# with one of c's keys through the tailcat CLI, so it doesn't depend on c's
# own daemon giving up its access.
probe_key="$work/c-probe.private.json"
read -r a_addr a_web < <(python3 - "$work/c/state.json" "$probe_key" <<'EOF2'
import base64, json, sys
s = json.load(open(sys.argv[1]))
cards = [json.loads(base64.b64decode(c["body"])) for c in s["cards"].values()]
a = next(m for m in cards if m["name"] == "a")
# The spare key is on c's card, but c's daemon doesn't dial with it, so the
# two don't collide.
json.dump({"Private": s["self"]["spareKey"]}, open(sys.argv[2], "w"))
print(a["addr"], a["shares"]["web"]["port"])
EOF2
)
probe() { printf 'GET / HTTP/1.0\r\n\r\n' | tailcat --key="$probe_key" "$a_addr" "$a_web" 2>/dev/null | grep -q '200 OK'; }
refused() { ! probe; }
wait_for 30 "the probe reached a/web with c's key before removal" probe
# a connects to a share of c's, which the removal should drop.
cw c share csh 1 >/dev/null
wait_for 60 "a saw c's share" sh -c "CLOWDER_HOME=$work/a '$bin' ls | grep -q '^c .*csh'"
cw a connect c/csh >/dev/null || fail "a connected to c/csh"
cw b remove --owner-key-stdin c <"$work/owner.key" >/dev/null || fail "b removed c"
wait_for 60 "a dropped c" sh -c "! CLOWDER_HOME=$work/a '$bin' ls | grep -q '^c '"
# a's file drops c before a's daemon reloads it; wait for the daemon.
reloaded() {
	python3 - "$work/a/status.json" "$1" <<'EOF3'
import json, re, sys
from datetime import datetime
mod = json.load(open(sys.argv[1])).get("stateMod", "")
m = re.fullmatch(r"(.+T[0-9:]+)(?:\.([0-9]+))?(Z|[+-][0-9:]+)", mod)
if not m:
    sys.exit(1)
secs = int(datetime.fromisoformat(m[1] + m[3].replace("Z", "+00:00")).timestamp())
ns = secs * 10**9 + int((m[2] or "").ljust(9, "0"))
sys.exit(0 if ns >= int(sys.argv[2]) else 1)
EOF3
}
dropped=$(python3 -c 'import os, sys; print(os.stat(sys.argv[1]).st_mtime_ns)' "$work/a/state.json")
wait_for 30 "a's daemon reloaded the state without c" reloaded "$dropped"
# a's daemon reads the removal from state.json at its next reload.
wait_for 30 "a refused c's key after removal" refused
for _ in 1 2 3; do probe && fail "a still served c's key after removal"; done
wait_for 60 "c lost access to a/web" http_down "$port"
out=$(cw a ls)
if grep -q '/csh' <<<"$out"; then fail "a kept its connection to the removed c: $out"; fi
ok "removal: a refuses c's keys, c's connection stopped, a dropped its connection to c"

# 6. a restarts with the same address, so its peers' copies stay right, and
# the relay region it saved is one the relay map has.
curl -sf --max-time 10 https://tailcat.dev/derpmap.json -o "$work/www/derpmap.json" || fail "fetched tailcat's relay map"
before=$(addr a a)
cw a down >/dev/null || fail "a stopped"
[ "$(daemons a)" = 0 ] || fail "a's daemon still ran after down"
cw a up >/dev/null || fail "a started again"
[ "$(addr a a)" = "$before" ] || fail "a's address changed across a restart"
[ "$(addr b a)" = "$before" ] || fail "b's copy of a's address changed"
python3 - "$work/a/state.json" "$work/www/derpmap.json" <<'EOF' || fail "a saved a region that isn't in the relay map"
import json, sys
region = json.load(open(sys.argv[1]))["self"].get("regionID")
sys.exit(str(region) not in json.load(open(sys.argv[2]))["Regions"])
EOF
ok "restart: a came back with the same address"

# 6b. up restarts a running daemon, so a new binary takes over.
daemon_pid() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["pid"])' "$work/$1/status.json"; }
old_pid=$(daemon_pid a)
out=$(cw a up) || fail "a's up while running"
grep -q restarted <<<"$out" || fail "up while running said: $out"
[ "$(daemon_pid a)" != "$old_pid" ] || fail "up didn't restart a's daemon"
[ "$(daemons a)" = 1 ] || fail "a ran $(daemons a) daemons after up"
ok "up: a running daemon restarts"

# 7. One daemon per home, and a relay change restarts it. Two commands that
# start d at once leave one daemon; relay restarts it on the new map; down
# leaves none.
mkdir -p "$work/d"
cw d up >/dev/null 2>&1 &
up1=$!
cw d up >/dev/null 2>&1 &
up2=$!
wait "$up1" && wait "$up2" || fail "d started"
[ "$(daemons d)" = 1 ] || fail "d ran $(daemons d) daemons after two ups at once"
if cw d relay "http://127.0.0.1:$web/nope.json" >/dev/null 2>"$work/badrelay"; then fail "d took a relay URL without a map"; fi
grep -q 'nothing changed' "$work/badrelay" || fail "a bad relay said: $(cat "$work/badrelay")"
grep -q default <<<"$(cw d relay)" || fail "d saved a bad relay"
gets() { grep -c 'GET /derpmap.json' "$work/www.log" || true; }
before=$(gets)
d_pid=$(daemon_pid d)
cw d relay "http://127.0.0.1:$web/derpmap.json" >/dev/null || fail "d switched relays"
# clowder checks the map, and then d's restarted daemon loads it.
[ "$(gets)" -ge $((before + 2)) ] || fail "d's daemon didn't load the new relay map"
[ "$(daemon_pid d)" != "$d_pid" ] || fail "the relay change didn't restart d"
[ "$(daemons d)" = 1 ] || fail "d ran $(daemons d) daemons after the relay change"
out=$(cw d ls)
if grep -q "isn't running" <<<"$out"; then fail "d wasn't running after the relay change"; fi
d_pid=$(daemon_pid d)
cw d relay default >/dev/null || fail "d went back to the default relay"
[ "$(daemon_pid d)" != "$d_pid" ] || fail "relay default didn't restart d"
cw d down >/dev/null || fail "d stopped"
[ "$(daemons d)" = 0 ] || fail "d's daemon still ran after down"
ok "lifecycle: one daemon per home; relay restarts it; down stops it"

# 8. c, removed, resets and joins again with a new identity.
ident() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["self"]["machineKey"])' "$work/c/state.json"; }
old_c=$(ident)
if cw c reset </dev/null >/dev/null 2>&1; then fail "reset went ahead without a yes"; fi
[ "$old_c" = "$(ident)" ] || fail "an unanswered reset changed c's identity"
cw c reset --yes >/dev/null || fail "c reset"
[ "$old_c" != "$(ident)" ] || fail "reset kept c's identity"
pair b c
knows c b || fail "c lists b after rejoining"
grep -q 'as c\.' "$work/join-b-c" || fail "c didn't keep its name: $(cat "$work/join-b-c")"
grep -q '^c joined\.' "$work/invite-b-c" || fail "b didn't report c's name: $(cat "$work/invite-b-c")"
wait_for 60 "a discovered the new c through b" knows a c
ok "reset: c asked first, kept its name, and rejoined with a new identity"

echo "PASS ($pass checks)"
