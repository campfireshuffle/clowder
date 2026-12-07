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
	'src.replace("if !running() {\n\t\tfmt.Println(\"Relay set.", "if true {\n\t\tfmt.Println(\"Relay set.")'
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

exit $failed
