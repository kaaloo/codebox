#!/usr/bin/env bash
# Test unitaire hermétique en CI pour macos-prerelease-smoke.sh.
# Valide les options CLI, les gardes de plateforme (échec fermé), l'isolation
# (aucune écriture dans HOME/MSB_HOME réels), la rédaction du rapport, ainsi que
# la propagation d'échec dans S5/S6 lorsque clean réussit après un start en échec.
#
# Remarque : la réussite de ce test valide la logique et les garde-fous du script
# uniquement — jamais l'exécution Hypervisor.framework / libkrun sur Apple Silicon.
set -euo pipefail

SCRIPT_DIR=$(CDPATH='' cd "$(dirname "$0")" && pwd)
TARGET="$SCRIPT_DIR/macos-prerelease-smoke.sh"

TEST_TMP_BASE="${TMPDIR:-/tmp}"
TEST_TMP_BASE="${TEST_TMP_BASE%/}"
TMP=$(mktemp -d "${TEST_TMP_BASE:-/tmp}/test-macos-smoke.XXXXXX")
trap 'chmod -R u+w "$TMP" 2>/dev/null || true; rm -rf "$TMP"' EXIT

checks=0
fail() {
	printf 'not ok - %s\n' "$1" >&2
	exit 1
}

dump_failure_diagnostics() {
	label=$1
	out_file=$2
	report_arg=${3:-}
	printf '=== sortie brute (%s) ===\n' "$label" >&2
	if [ -s "$out_file" ]; then
		cat "$out_file" >&2 || true
	else
		printf '(vide)\n' >&2
	fi
	if [ -n "$report_arg" ] && [ -s "$report_arg" ]; then
		printf '=== rapport généré (%s) ===\n' "$label" >&2
		cat "$report_arg" >&2 || true
	fi
}

# 1. Vérification syntaxique + aide en français
bash -n "$TARGET" || fail "échec de bash -n"
help_out=$(bash "$TARGET" --help)
grep -Fq "Usage : bash apps/codebox/tests/integration/qualification/macos-prerelease-smoke.sh" <<<"$help_out" || fail "--help ne contient pas l'en-tête Usage en français"
grep -Fq -- "--dry-run" <<<"$help_out" || fail "--help ne mentionne pas --dry-run"
checks=$((checks + 1))

# 2. Option inconnue et --binary inexistant doivent échouer fermé (code 2) en français
if bash "$TARGET" --unknown-flag >"$TMP/unknown.out" 2>&1; then
	fail "une option inconnue a réussi à tort"
fi
grep -Fq "option inconnue" "$TMP/unknown.out" || fail "message d'option inconnue absent"

if CODEBOX_SMOKE_OS_OVERRIDE=Darwin CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 bash "$TARGET" --dry-run --binary "$TMP/does-not-exist" >"$TMP/badbin.out" 2>&1; then
	fail "un --binary inexistant a réussi à tort"
fi
grep -Fq -- "--binary doit désigner un fichier exécutable" "$TMP/badbin.out" || fail "message d'erreur --binary en français absent"
checks=$((checks + 1))

# 3. Les hôtes non-macOS ou non-arm64 doivent échouer fermé sans surcharge
if CODEBOX_SMOKE_OS_OVERRIDE=Linux CODEBOX_SMOKE_ARCH_OVERRIDE=x86_64 bash "$TARGET" --dry-run >"$TMP/nonmac.out" 2>&1; then
	fail "un hôte Linux a réussi sans surcharge"
fi
grep -Fq "macOS Apple Silicon (Darwin/arm64) requis" "$TMP/nonmac.out" || fail "le refus non-macOS ne mentionne pas Darwin/arm64 en français"

if CODEBOX_SMOKE_OS_OVERRIDE=Darwin CODEBOX_SMOKE_ARCH_OVERRIDE=x86_64 bash "$TARGET" --dry-run >"$TMP/intel.out" 2>&1; then
	fail "un hôte macOS Intel a réussi à tort"
fi
grep -Fq "macOS Apple Silicon (Darwin/arm64) requis" "$TMP/intel.out" || fail "le refus macOS Intel ne mentionne pas Darwin/arm64 en français"
checks=$((checks + 1))

# 4. L'absence de Hypervisor.framework en mode réel sur Darwin/arm64 doit échouer fermé
if CODEBOX_SMOKE_OS_OVERRIDE=Darwin CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 CODEBOX_SMOKE_HV_PATH="$TMP/no-hv" bash "$TARGET" >"$TMP/nohv.out" 2>&1; then
	fail "l'absence de Hypervisor.framework a réussi à tort"
fi
grep -Fq "Hypervisor.framework introuvable" "$TMP/nohv.out" || fail "le refus Hypervisor.framework en français est absent"
checks=$((checks + 1))

# 5. Simulation avec HOME/MSB_HOME isolés et faux binaire : vérifie l'absence
# de mutation hôte, l'écriture du rapport et la rédaction des données sensibles
fake_home="$TMP/secret-home-alice"
fake_msb="$TMP/secret-msb-home"
mkdir -p "$fake_home" "$fake_msb"

fake_bin="$TMP/fake-codebox"
cat > "$fake_bin" <<EOF
#!/bin/sh
if [ "\${1:-}" = "version" ]; then
  printf 'codebox 0.99.0 home=%s path=/Users/alice-dev/work key=synthetic-macos-smoke-openai-compat-key-not-a-secret canary=host-canary-not-a-secret\n' "$fake_home"
  exit 0
fi
exit 0
EOF
chmod +x "$fake_bin"

report_file="$TMP/report.md"
if ! HOME="$fake_home" \
	USER="alice-dev" \
	MSB_HOME="$fake_msb" \
	CODEBOX_SMOKE_ALLOW_NON_MACOS=1 \
	bash "$TARGET" --dry-run --binary "$fake_bin" --report "$report_file" >"$TMP/dryrun.out" 2>&1
then
	dump_failure_diagnostics "simulation" "$TMP/dryrun.out" "$report_file"
	fail "la simulation isolée a échoué"
fi

test -s "$report_file" || fail "la simulation n'a pas écrit le rapport"
grep -Fq "SIMULATION (aucune microVM exécutée)" "$report_file" || fail "verdict SIMULATION absent du rapport"
grep -Fq "| S1 |" "$report_file" || fail "ligne S1 absente"
grep -Fq "| S5 |" "$report_file" || fail "ligne S5 absente"
grep -Fq "<HOST_HOME>" "$report_file" || fail "HOST_HOME non rédigé"
grep -Fq "/<USER>/" "$report_file" || fail "segment utilisateur non rédigé"
grep -Fq "<REDACTED_SYNTHETIC_KEY>" "$report_file" || fail "clé synthétique non rédigée"
grep -Fq "<REDACTED_CANARY>" "$report_file" || fail "marqueur .env non rédigé"

for leaked in "$fake_home" "alice-dev" "synthetic-macos-smoke-openai-compat-key-not-a-secret" "host-canary-not-a-secret"; do
	if grep -Fq "$leaked" "$report_file"; then
		fail "le rapport a fuité une valeur sensible : $leaked"
	fi
done

if [ -n "$(ls -A "$fake_home")" ]; then
	fail "la simulation a modifié le HOME réel"
fi
if [ -n "$(ls -A "$fake_msb")" ]; then
	fail "la simulation a modifié le MSB_HOME réel"
fi
checks=$((checks + 1))

# 6. Les options --skip-installer et --with-guest-agents sont reflétées dans le rapport
flag_report="$TMP/flags-report.md"
if ! HOME="$fake_home" \
	USER="alice-dev" \
	MSB_HOME="$fake_msb" \
	CODEBOX_SMOKE_ALLOW_NON_MACOS=1 \
	bash "$TARGET" --dry-run --skip-installer --with-guest-agents --binary "$fake_bin" --report "$flag_report" >"$TMP/flags.out" 2>&1
then
	dump_failure_diagnostics "options --skip-installer/--with-guest-agents" "$TMP/flags.out" "$flag_report"
	fail "la simulation avec options a échoué"
fi
grep -Fq "| S2 | Installateur POSIX pipé et kqueue macOS | **IGNORÉ** |" "$flag_report" || fail "--skip-installer n'a pas marqué S2 IGNORÉ"
grep -Fq "| S6 | Agents invités réseau (--with-guest-agents) | **SIMULATION** |" "$flag_report" || fail "--with-guest-agents n'a pas marqué S6 SIMULATION"
checks=$((checks + 1))

# Faux binaire `go` hermétique reproduisant le comportement réel de Go :
# - `go env GOCACHE|GOMODCACHE|GOPATH` résout depuis $HOME si non défini ;
# - `go -C ... test ... ./tests/e2e` et `go build -o ... ./cmd/codebox` écrivent
#   un cache de compilation et un module en lecture seule (0555/0444) dans
#   GOMODCACHE, reproduisant exactement la panne macOS/Linux si run_go_isolated
#   fuit vers le HOME réel ou si cleanup() ne rend pas WORK_ROOT inscriptible.
fake_go_bin="$TMP/fake-go-bin"
mkdir -p "$fake_go_bin"
cat > "$fake_go_bin/go" <<'EOF'
#!/bin/sh
set -eu
if [ "${1:-}" = "env" ]; then
	case "${2:-}" in
		GOCACHE)
			printf '%s\n' "${GOCACHE:-$HOME/.cache/go-build}"
			exit 0
			;;
		GOMODCACHE)
			eff_gopath="${GOPATH:-$HOME/go}"
			printf '%s\n' "${GOMODCACHE:-$eff_gopath/pkg/mod}"
			exit 0
			;;
		GOPATH)
			printf '%s\n' "${GOPATH:-$HOME/go}"
			exit 0
			;;
	esac
	exit 0
fi

eff_gopath="${GOPATH:-$HOME/go}"
eff_modcache="${GOMODCACHE:-$eff_gopath/pkg/mod}"
eff_gocache="${GOCACHE:-$HOME/.cache/go-build}"

mkdir -p "$eff_gocache"
if [ ! -d "$eff_modcache/example.com/readonly@v1.0.0" ]; then
	mkdir -p "$eff_modcache/example.com/readonly@v1.0.0"
fi
printf 'cache\n' > "$eff_gocache/probe"
if [ ! -e "$eff_modcache/example.com/readonly@v1.0.0/mod.go" ]; then
	printf 'package readonly\n' > "$eff_modcache/example.com/readonly@v1.0.0/mod.go"
	chmod 444 "$eff_modcache/example.com/readonly@v1.0.0/mod.go"
	chmod 555 "$eff_modcache/example.com/readonly@v1.0.0"
fi

if [ "${1:-}" = "build" ]; then
	out=""
	shift
	while [ "$#" -gt 0 ]; do
		if [ "$1" = "-o" ] && [ "$#" -ge 2 ]; then
			out=$2
			shift 2
		else
			shift
		fi
	done
	[ -n "$out" ] || exit 1
	if [ -n "${FAKE_GO_BUILD_SOURCE:-}" ] && [ -f "$FAKE_GO_BUILD_SOURCE" ]; then
		cp "$FAKE_GO_BUILD_SOURCE" "$out"
		chmod +x "$out"
		exit 0
	fi
	printf '#!/bin/sh\nprintf "codebox 0.99.0-built\\n"\n' > "$out"
	chmod +x "$out"
	exit 0
fi

if [ -n "${FAKE_GO_LOG:-}" ]; then
	printf '%s\n' "$*" >> "$FAKE_GO_LOG"
fi
printf '=== RUN TestFakeE2E\n--- PASS: TestFakeE2E (0.00s)\nPASS\n'
exit 0
EOF
chmod +x "$fake_go_bin/go"

smoke_tmpdir="$TMP/smoke-tmpdir"
mkdir -p "$smoke_tmpdir"

# 7. Régression propagation d'échec, isolation Go et nettoyage modcache 0555/0444 :
# en exécution simulée Darwin/arm64 avec Hypervisor.framework factice, si `start`
# échoue mais que `clean` réussit, S5 et S6 doivent retourner ÉCHEC et le verdict
# doit être NO-GO (jamais masqué par clean ni transformé en GO), tout en laissant
# HOME/MSB_HOME réels intacts même lorsque Go écrit dans GOMODCACHE/GOCACHE.
fake_hv="$TMP/fake-hv"
mkdir -p "$fake_hv"

failing_start_bin="$TMP/failing-start-codebox"
cat > "$failing_start_bin" <<'EOF'
#!/bin/sh
cmd="${1:-}"
case "$cmd" in
  version)
    printf 'codebox 0.99.0-test\n'
    exit 0
    ;;
  doctor)
    printf 'runtime absent\n' >&2
    exit 1
    ;;
  auth|init)
    exit 0
    ;;
  start)
    printf 'échec simulé du démarrage microVM\n' >&2
    exit 1
    ;;
  clean)
    printf 'nettoyage réussi\n'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
chmod +x "$failing_start_bin"

fail_report="$TMP/fail-report.md"
if (
	unset GOPATH GOMODCACHE GOCACHE GOENV
	TMPDIR="$smoke_tmpdir" \
	PATH="$fake_go_bin:$PATH" \
	HOME="$fake_home" \
	USER="alice-dev" \
	MSB_HOME="$fake_msb" \
	CODEBOX_SMOKE_OS_OVERRIDE=Darwin \
	CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 \
	CODEBOX_SMOKE_HV_PATH="$fake_hv" \
		bash "$TARGET" --skip-installer --with-guest-agents --binary "$failing_start_bin" --report "$fail_report"
); then
	fail "un start en échec avec clean réussi a produit GO à tort"
fi
grep -Fq "NO-GO" "$fail_report" || fail "verdict NO-GO absent après échec de start"
grep -Fq "| S5 | MicroVM libkrun, espace scellé, PTY 30x90, restart et export | **ÉCHEC** |" "$fail_report" || fail "S5 n'a pas propagé l'échec de start"
grep -Fq "| S6 | Agents invités réseau (--with-guest-agents) | **ÉCHEC** |" "$fail_report" || fail "S6 n'a pas propagé l'échec de start malgré clean=0"
if [ -n "$(ls -A "$fake_home")" ] || [ -n "$(ls -A "$fake_msb")" ]; then
	fail "l'exécution échouée a modifié HOME ou MSB_HOME réels"
fi
if [ -n "$(ls -A "$smoke_tmpdir")" ]; then
	fail "cleanup() a laissé des fichiers résiduels dans TMPDIR après création d'un modcache en lecture seule"
fi
checks=$((checks + 1))

# 8. Régression prérequis manquant sans --dry-run : l'absence de python3 doit
# refuser l'exécution (code 2) au lieu de sauter la microVM et produire GO.
empty_path_bin="$TMP/no-python-bin"
mkdir -p "$empty_path_bin"
for tool in bash sh git dirname basename pwd mktemp mkdir cat chmod rm env awk tr sed grep ls uname id; do
	tool_path=$(command -v "$tool" 2>/dev/null || true)
	if [ -n "$tool_path" ]; then
		ln -sf "$tool_path" "$empty_path_bin/$tool"
	fi
done
if PATH="$empty_path_bin" \
	CODEBOX_SMOKE_OS_OVERRIDE=Darwin \
	CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 \
	CODEBOX_SMOKE_HV_PATH="$fake_hv" \
	bash "$TARGET" --skip-installer --binary "$fake_bin" >"$TMP/nopy.out" 2>&1
then
	fail "l'absence de python3 en mode réel a réussi à tort"
fi
grep -Fq "python3 est requis" "$TMP/nopy.out" || fail "message d'erreur python3 requis absent"
checks=$((checks + 1))

# 9. Parcours complet simulé (S1 build isolé + S3 Go isolé + S4 + S5 PTY 30x90 +
# restart + workspace export strict + S6 Pi) : vérifie le contrat réel des
# arguments `workspace status`/`workspace export` (sans --runtime microsandbox), le
# harnais Python PTY (TIOCSWINSZ 30x90), l'isolation même lorsque GOPATH/
# GOMODCACHE/GOCACHE pointent dans le HOME réel, et le verdict GO.
passing_bin="$TMP/passing-codebox"
cat > "$passing_bin" <<'EOF'
#!/bin/sh
cmd="${1:-}"
case "$cmd" in
  version)
    printf 'codebox 0.99.0-pass\n'
    exit 0
    ;;
  doctor)
    printf 'runtime absent\n' >&2
    exit 1
    ;;
  auth|init|start|stop|restart|clean)
    exit 0
    ;;
  workspace)
    sub="${2:-}"
    case "$sub" in
      status)
        if [ "$#" -ne 2 ]; then
          printf 'option workspace status inconnue : %s\n' "${3:-}" >&2
          exit 2
        fi
        printf 'Exclus par le filtre par défaut :\n  .env (fichier .env)\n'
        exit 0
        ;;
      export)
        if [ "$#" -ne 4 ] || [ "${3:-}" != "--out" ] || [ -z "${4:-}" ]; then
          printf 'option workspace export inconnue : %s (attendu : --out <file>)\n' "${3:-}" >&2
          exit 2
        fi
        out=$4
        marker=$(cat "$HOME/.smoke-marker" 2>/dev/null || echo "missing")
        printf '+%s\n' "$marker" > "$out"
        exit 0
        ;;
    esac
    exit 1
    ;;
  shell)
    # Lire la commande envoyée dans le vrai PTY et exécuter stty size sur le PTY réel.
    IFS= read -r line || exit 1
    stty size
    case "$line" in
      *SMOKE_PTY_OK*)
        marker=$(printf '%s\n' "$line" | sed -n "s/.*'\(smoke-marker-[0-9]*\)'.*/\1/p")
        printf '%s\n' "$marker" > "$HOME/.smoke-marker"
        printf 'smoke-readme\nSMOKE_PTY_OK:%s\n' "$marker"
        ;;
      *SMOKE_PERSIST_OK*)
        marker=$(cat "$HOME/.smoke-marker")
        printf '%s\nSMOKE_PERSIST_OK:%s\n' "$marker" "$marker"
        ;;
      *SMOKE_PI_*)
        printf 'pi 0.67.68\nSMOKE_PI_OK\n'
        ;;
      *)
        exit 1
        ;;
    esac
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
chmod +x "$passing_bin"

go_report="$TMP/go-report.md"
fake_go_log="$TMP/fake-go.log"
if ! TMPDIR="$smoke_tmpdir" \
	PATH="$fake_go_bin:$PATH" \
	FAKE_GO_BUILD_SOURCE="$passing_bin" \
	FAKE_GO_LOG="$fake_go_log" \
	GOPATH="$fake_home/go" \
	GOMODCACHE="$fake_home/go/pkg/mod" \
	GOCACHE="$fake_home/.cache/go-build" \
	HOME="$fake_home" \
	USER="alice-dev" \
	MSB_HOME="$fake_msb" \
	CODEBOX_SMOKE_OS_OVERRIDE=Darwin \
	CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 \
	CODEBOX_SMOKE_HV_PATH="$fake_hv" \
	bash "$TARGET" --skip-installer --with-guest-agents --report "$go_report" >"$TMP/go-run.out" 2>&1
then
	dump_failure_diagnostics "parcours simulé complet" "$TMP/go-run.out" "$go_report"
	fail "le parcours simulé complet a échoué"
fi

grep -Fq "**GO**" "$go_report" || fail "verdict GO absent du rapport complet simulé"
grep -Fq "| S1 | Inventaire du binaire candidat | **SUCCÈS** |" "$go_report" || fail "S1 build isolé n'est pas SUCCÈS"
grep -Fq "| S3 | Parcours PTY sur le vrai binaire | **SUCCÈS** |" "$go_report" || fail "S3 go test isolé n'est pas SUCCÈS"
grep -Fq "| S5 | MicroVM libkrun, espace scellé, PTY 30x90, restart et export | **SUCCÈS** |" "$go_report" || fail "S5 n'est pas SUCCÈS sur le parcours PTY 30x90"
grep -Fq "| S6 | Agents invités réseau (--with-guest-agents) | **SUCCÈS** |" "$go_report" || fail "S6 n'est pas SUCCÈS sur le parcours Pi simulé"
grep -Fq "./tests/e2e" "$fake_go_log" || fail "S3 n'a pas invoqué go test ./tests/e2e"
if [ -n "$(ls -A "$fake_home")" ] || [ -n "$(ls -A "$fake_msb")" ]; then
	fail "le parcours simulé complet a modifié HOME ou MSB_HOME réels"
fi
if [ -n "$(ls -A "$smoke_tmpdir")" ]; then
	fail "cleanup() a laissé des fichiers résiduels dans TMPDIR après le parcours complet"
fi
checks=$((checks + 1))

# 10. Régression fermeture PTY avant fin de processus (course macOS XNU ttyclose / EOF avant reap) :
# un binaire `codebox shell` qui écrit sa sortie PTY puis ferme ses descripteurs
# avant la fin de son exit() ne doit ni perdre sa sortie ni être tué par un faux
# dépassement de délai dans run_pty_shell_probe.
early_close_bin="$TMP/early-close-codebox"
awk '
  /^  shell\)/ { in_shell = 1 }
  in_shell && /^    exit 0$/ {
    print "    exec <&- >&- 2>&-"
    print "    sleep 0.15"
    print "    exit 0"
    in_shell = 0
    next
  }
  { print }
' "$passing_bin" > "$early_close_bin"
chmod +x "$early_close_bin"

early_close_report="$TMP/early-close-report.md"
if ! TMPDIR="$smoke_tmpdir" \
	PATH="$fake_go_bin:$PATH" \
	HOME="$fake_home" \
	USER="alice-dev" \
	MSB_HOME="$fake_msb" \
	CODEBOX_SMOKE_OS_OVERRIDE=Darwin \
	CODEBOX_SMOKE_ARCH_OVERRIDE=arm64 \
	CODEBOX_SMOKE_HV_PATH="$fake_hv" \
	bash "$TARGET" --skip-installer --with-guest-agents --binary "$early_close_bin" --report "$early_close_report" >"$TMP/early-close.out" 2>&1
then
	dump_failure_diagnostics "fermeture PTY avant fin de processus" "$TMP/early-close.out" "$early_close_report"
	fail "run_pty_shell_probe a échoué lorsque le processus enfant ferme le PTY avant son exit()"
fi
grep -Fq "**GO**" "$early_close_report" || fail "verdict GO absent après fermeture PTY anticipée"
grep -Fq "| S5 | MicroVM libkrun, espace scellé, PTY 30x90, restart et export | **SUCCÈS** |" "$early_close_report" || fail "S5 a échoué sur fermeture PTY anticipée"
grep -Fq "| S6 | Agents invités réseau (--with-guest-agents) | **SUCCÈS** |" "$early_close_report" || fail "S6 a échoué sur fermeture PTY anticipée"
checks=$((checks + 1))

printf 'ok - %d contrôles du script de fumée pré-release macOS réussis\n' "$checks"
