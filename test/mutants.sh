#!/usr/bin/env bash
# Each mutant breaks one promise on purpose. The unit tests or test/e2e.sh
# must fail on every one.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
failed=0

# mutant <name> <file> <python expression that rewrites src>
mutant() {
	local name=$1 file=$2 rewrite=$3 copy
	copy=$(mktemp -d "${TMPDIR:-/tmp}/clowder-mutant.XXXXXX")
	rsync -a --exclude .git "$root/" "$copy/"
	python3 - "$copy/$file" "$rewrite" <<'EOF'
import sys
path, rewrite = sys.argv[1], sys.argv[2]
src = open(path).read()
new = eval(rewrite, {"src": src})
if new == src:
    sys.exit(f"mutant didn't change {path}")
open(path, "w").write(new)
EOF
	if ! (cd "$copy" && go test ./... >"$copy/unit.log" 2>&1); then
		echo "killed: $name (unit: $(grep -m1 -e '--- FAIL' -e '^#' "$copy/unit.log"))"
	elif "$copy/test/e2e.sh" >"$copy/e2e.log" 2>&1; then
		echo "SURVIVED: $name"
		failed=1
	else
		echo "killed: $name ($(grep -m1 '^FAIL' "$copy/e2e.log"))"
	fi
	rm -rf "$copy"
}

mutant "removed members keep access" state.go \
	'src.replace("n != 1 || m.Removed || found", "n != 1 || m.Removed && false || found")'
# Sync both pushes and pulls, so break both directions.
mutant "sync never spreads news" daemon.go \
	'src.replace("s.mergeMsg(reply)", "_ = reply").replace("s.mergeMsg(msg)", "_ = msg")'
mutant "signatures aren't checked" identity.go \
	'src.replace("|| !ed25519.Verify(pub, signed(kind, s.Body), s.Sig)", "")'
mutant "any owner key is accepted" owner.go \
	'src.replace("if keyID(pubOf(k)) != st.Self.Owner {", "if false {")'
mutant "joins are accepted without asking" pair.go \
	'src.replace("if !again && !ask(b.Name, fingerprint(msg.ID)) {", "if !again && !ask(b.Name, fingerprint(msg.ID)) && false {")'
mutant "control messages have no size limit" wire.go \
	'src.replace("if len(line)+len(chunk) > maxMessage {", "if false {")'
mutant "an older card replaces a newer one" state.go \
	'src.replace("b.Seq <= ours.Seq", "false")'
mutant "state is world-readable" state.go \
	'src.replace("os.WriteFile(tmp, b, 0o600)", "os.WriteFile(tmp, b, 0o644)")'
mutant "a daemon takes no lock" daemon.go \
	'src.replace("syscall.F_SETLK, &lk); err != nil {", "syscall.F_SETLK, &lk); err != nil && false {")'
mutant "down doesn't stop the daemon" service.go \
	'src.replace("pid := daemonPID()\n\t\tif pid == 0 {", "pid := 0\n\t\tif pid == 0 {")'
mutant "relay doesn't restart the daemon" main.go \
	'src.replace("if !running() {\n\t\tfmt.Fprintf(out, \"Relay set to", "if true {\n\t\tfmt.Fprintf(out, \"Relay set to")'
mutant "a restart picks a new region" daemon.go \
	'src.replace("if ci.RegionID == 0 || ci.Expand", "if true || ci.Expand")'
mutant "a region missing from the map is kept" daemon.go \
	'src.replace("ci.RegionID == 0 || ci.Expand(context.Background(), opts...) != nil", "ci.RegionID == 0")'
mutant "the made-up region is saved" daemon.go \
	'src.replace("s.Self.RegionID = int(region.RegionID)", "s.Self.RegionID = 1")'
mutant "connect claims a port it couldn't bind" main.go \
	'src.replace("case cs.Error == \"\":", "case true:")'
mutant "peers never re-introduce themselves" daemon.go \
	'src.replace("p.client.Ping(ctx)", "(tailcat.PingResult{}), error(nil)")'

mutant "connect again picks a new port" main.go \
	'src.replace("if port == 0 {\n\t\t\t\tport = p.Port", "if false {\n\t\t\t\tport = p.Port")'
mutant "sharing a name again says nothing replaced" main.go \
	'src.replace("case old.Target == target && old.Proto == proto:", "case old != nil:")'
mutant "unsharing nothing fails" main.go \
	'src.replace("if !found {\n\t\tfmt.Fprintf(out, \"Nothing is shared as %s; nothing to do.\\n\", name)\n\t\treturn nil", "if !found {\n\t\treturn errors.New(\"nothing\")")'
mutant "a removal keeps connections to the machine" state.go \
	'src.replace("s.dropConnects(id)\n\t\t\tchanged = true", "changed = true")'
mutant "disconnect misses a leftover connection" main.go \
	'src.replace("if s.connName(c) == ref {", "if m := s.Members[c.Peer]; m != nil && !m.Removed && s.connName(c) == ref {")'
mutant "remove doesn't count the dropped connections" main.go \
	'src.replace("dropped = s.remove(owner, id)", "s.remove(owner, id)")'
mutant "ls doesn't mark a gone share" main.go \
	'src.replace("if _, ok := m.Shares[c.Share]; !ok {", "if false {")'
mutant "relay saves a URL without a map" main.go \
	'src.replace("} else if err := checkRelayMap(url); err != nil {", "} else if err := error(nil); err != nil {")'
mutant "this machine's name is unknown" state.go \
	'src.replace("if name == s.Me().Name {\n\t\treturn \"\", fmt.Errorf", "if false {\n\t\treturn \"\", fmt.Errorf")'
mutant "invite reports the asked-for name" pair.go \
	'src.replace("return reply, st.uniqueName(msg.ID, b.Name), nil", "return reply, b.Name, nil")'
mutant "reset forgets the name" nc.go \
	'src.replace("st := newState(name)", "st := newState(\"\")")'
mutant "reset doesn't ask" nc.go \
	'src.replace("if !yes && !in.confirm(", "if false && !in.confirm(")'
mutant "up leaves a running daemon" service.go \
	'src.replace("if err := stopDaemon(); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treturn startDetached(exe)", "return startDetached(exe)")'
mutant "Linux keeps files in ~/.config" state.go \
	'src.replace("\".local\", \"state\", \"clowder\"", "\".config\", \"clowder\"")'
mutant "the service runs the Cellar path" service.go \
	'src.replace("\treturn link\n", "\treturn exe\n")'
mutant "version ignores the build information" main.go \
	'src.replace("return bi.Main.Version", "return \"dev\"")'
mutant "--help is an error" main.go \
	'src.replace("case errors.Is(err, flag.ErrHelp):", "case false:")'
mutant "completion offers no shares" completion.go \
	'src.replace("got = append(got, m.Name+\"/\"+share)", "_ = share")'

exit $failed
