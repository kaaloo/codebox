#!/usr/bin/env bash
# Exécuteur isolé en une commande pour la fumée pré-release sur macOS Apple Silicon.
#
# Les runners GitHub Actions macos-15 n'exposent pas la virtualisation imbriquée
# (Hypervisor.framework) : la preuve réelle d'une microVM libkrun, de kqueue sur
# stdin et de l'attachement PTY doit s'exécuter sur un Mac Apple Silicon avant de
# fusionner une PR de publication CLI.
#
# Tout s'exécute dans un dossier temporaire jetable (HOME, XDG_*, MSB_HOME,
# trousseau scellé et marqueurs synthétiques) afin de ne jamais modifier la
# configuration, le Trousseau ou les sandboxes réels du poste.
set -euo pipefail

SCRIPT_DIR=$(CDPATH='' cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(CDPATH='' cd "$SCRIPT_DIR/../../../../.." && pwd)
APPS_CODEBOX="$REPO_ROOT/apps/codebox"

BINARY_ARG=""
REPORT_PATH=""
DRY_RUN=0
WITH_GUEST_AGENTS=0
SKIP_INSTALLER=0

usage() {
	cat <<'EOF'
Usage : bash apps/codebox/tests/integration/qualification/macos-prerelease-smoke.sh [options]

Exécute une séquence de fumée pré-release isolée et non destructive sur macOS Apple Silicon :
  S1  Inventaire du binaire candidat (version, commit, version macOS, architecture)
  S2  Installateur POSIX pipé (curl | sh) et contrôle kqueue sur fd 0 (#560)
  S3  Parcours PTY sur le vrai binaire (apps/codebox/tests/e2e, si présent et Go disponible)
  S4  Garde lecture seule de doctor + init isolé + non-chargement d'un .env synthétique
  S5  MicroVM libkrun réelle avec le binaire candidat : start, exclusion .env,
      attachement PTY (codebox shell, taille 30x90), stop/restart, persistance,
      workspace export et nettoyage
  S6  Optionnel (--with-guest-agents) : vérification des agents invités OpenCode
      et Pi dans des projets isolés

Options :
  --binary CHEMIN      Utiliser un binaire codebox déjà compilé au lieu de compiler ./cmd/codebox
  --report CHEMIN      Écrire le rapport Markdown rédigé dans CHEMIN (défaut : sortie standard)
  --with-guest-agents  Vérifier aussi la préparation réseau des agents invités OpenCode et Pi
  --skip-installer     Ignorer le contrôle S2 de l'installateur POSIX
  --dry-run            Vérifier les prérequis, l'isolation et la rédaction sans démarrer de microVM
  --help, -h           Afficher cette aide et quitter
EOF
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--binary)
			[ "$#" -ge 2 ] || { printf 'erreur : --binary exige un chemin de fichier\n' >&2; exit 2; }
			BINARY_ARG=$2
			shift 2
			;;
		--report)
			[ "$#" -ge 2 ] || { printf 'erreur : --report exige un chemin de fichier\n' >&2; exit 2; }
			REPORT_PATH=$2
			shift 2
			;;
		--with-guest-agents)
			WITH_GUEST_AGENTS=1
			shift
			;;
		--skip-installer)
			SKIP_INSTALLER=1
			shift
			;;
		--dry-run)
			DRY_RUN=1
			shift
			;;
		--help|-h)
			usage
			exit 0
			;;
		*)
			printf 'erreur : option inconnue : %s\n' "$1" >&2
			usage >&2
			exit 2
			;;
	esac
done

ORIGINAL_HOME="${HOME:-}"
ORIGINAL_USER="${USER:-$(id -un 2>/dev/null || echo inconnu)}"
HOST_OS="${CODEBOX_SMOKE_OS_OVERRIDE:-$(uname -s)}"
HOST_ARCH="${CODEBOX_SMOKE_ARCH_OVERRIDE:-$(uname -m)}"
HV_FRAMEWORK="${CODEBOX_SMOKE_HV_PATH:-/System/Library/Frameworks/Hypervisor.framework}"

if [ "$HOST_OS" != "Darwin" ] || [ "$HOST_ARCH" != "arm64" ]; then
	if [ "$DRY_RUN" -eq 1 ] && [ "${CODEBOX_SMOKE_ALLOW_NON_MACOS:-0}" = "1" ]; then
		:
	else
		printf 'erreur : macOS Apple Silicon (Darwin/arm64) requis ; hôte détecté : %s/%s\n' "$HOST_OS" "$HOST_ARCH" >&2
		exit 2
	fi
fi

if [ "$DRY_RUN" -eq 0 ] && [ ! -e "$HV_FRAMEWORK" ]; then
	printf 'erreur : Hypervisor.framework introuvable à %s\n' "$HV_FRAMEWORK" >&2
	exit 2
fi

if [ -n "$BINARY_ARG" ]; then
	if [ ! -f "$BINARY_ARG" ] || [ ! -x "$BINARY_ARG" ]; then
		printf 'erreur : --binary doit désigner un fichier exécutable : %s\n' "$BINARY_ARG" >&2
		exit 2
	fi
	BINARY_ARG=$(CDPATH='' cd "$(dirname "$BINARY_ARG")" && printf '%s/%s' "$(pwd)" "$(basename "$BINARY_ARG")")
fi

# En exécution réelle, échouer immédiatement si un prérequis obligatoire pour
# les étapes matérielles (git, python3 pour le PTY, ou go pour compiler) manque.
if [ "$DRY_RUN" -eq 0 ]; then
	if ! command -v git >/dev/null 2>&1; then
		printf 'erreur : git est requis pour exécuter la fumée pré-release\n' >&2
		exit 2
	fi
	if ! command -v python3 >/dev/null 2>&1; then
		printf 'erreur : python3 est requis pour vérifier l'\''attachement PTY de la microVM\n' >&2
		exit 2
	fi
	if [ -z "$BINARY_ARG" ] && ! command -v go >/dev/null 2>&1; then
		printf 'erreur : la chaîne Go est requise sans --binary pour compiler codebox\n' >&2
		exit 2
	fi
fi

SMOKE_TMP_BASE="${TMPDIR:-/tmp}"
SMOKE_TMP_BASE="${SMOKE_TMP_BASE%/}"
WORK_ROOT=$(mktemp -d "${SMOKE_TMP_BASE:-/tmp}/codebox-macos-smoke.XXXXXX")
RESULTS_FILE="$WORK_ROOT/results.tsv"
LOG_DIR="$WORK_ROOT/logs"
mkdir -p "$LOG_DIR"
: > "$RESULTS_FILE"

SYNTHETIC_KEY="synthetic-macos-smoke-openai-compat-key-not-a-secret"
SYNTHETIC_DOTENV_CANARY="host-canary-not-a-secret"
SMOKE_MARKER="smoke-marker-$$"
SMOKE_PROJECT=""
SMOKE_PI_PROJECT=""
CANDIDATE_BIN=""

# Préparer un environnement hôte complètement isolé avant d'installer le trap.
SMOKE_HOME="$WORK_ROOT/home"
SMOKE_MSB_HOME="$WORK_ROOT/msb-home"
SEALED_BIN="$WORK_ROOT/sealed-bin"
mkdir -p \
	"$SMOKE_HOME/.config" \
	"$SMOKE_HOME/.local/bin" \
	"$SMOKE_HOME/.local/share" \
	"$SMOKE_HOME/.local/state" \
	"$SMOKE_HOME/.cache" \
	"$SMOKE_MSB_HOME" \
	"$SEALED_BIN"

cat > "$SMOKE_HOME/.gitconfig" <<'EOF'
[user]
	name = Codebox Fumee Pre-Release
	email = smoke@example.gouv.fr
[init]
	defaultBranch = main
EOF

# Sceller la CLI native du Trousseau macOS pour ne jamais toucher le trousseau
# réel du poste ni déclencher de boîte de dialogue graphique.
cat > "$SEALED_BIN/security" <<'EOF'
#!/bin/sh
printf 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\n' >&2
exit 44
EOF
chmod +x "$SEALED_BIN/security"

SMOKE_PATH="$SEALED_BIN:$SMOKE_HOME/.local/bin:${PATH:-/usr/local/bin:/usr/bin:/bin}"

run_isolated() {
	env -i \
		HOME="$SMOKE_HOME" \
		USER="codebox-smoke" \
		LOGNAME="codebox-smoke" \
		PATH="$SMOKE_PATH" \
		SHELL="/bin/zsh" \
		TERM="${TERM:-xterm-256color}" \
		LANG="C.UTF-8" \
		XDG_CONFIG_HOME="$SMOKE_HOME/.config" \
		XDG_DATA_HOME="$SMOKE_HOME/.local/share" \
		XDG_STATE_HOME="$SMOKE_HOME/.local/state" \
		XDG_CACHE_HOME="$SMOKE_HOME/.cache" \
		MSB_HOME="$SMOKE_MSB_HOME" \
		MSB_BACKEND="local" \
		GIT_CONFIG_GLOBAL="$SMOKE_HOME/.gitconfig" \
		GIT_CONFIG_NOSYSTEM="1" \
		"$@"
}

run_go_isolated() {
	mkdir -p \
		"$SMOKE_HOME/go/pkg/mod" \
		"$SMOKE_HOME/.cache/go-build" \
		"$SMOKE_HOME/.config/go" \
		"$WORK_ROOT/go-tmp"
	(
		export HOME="$SMOKE_HOME"
		export USER="codebox-smoke"
		export LOGNAME="codebox-smoke"
		export XDG_CONFIG_HOME="$SMOKE_HOME/.config"
		export XDG_DATA_HOME="$SMOKE_HOME/.local/share"
		export XDG_STATE_HOME="$SMOKE_HOME/.local/state"
		export XDG_CACHE_HOME="$SMOKE_HOME/.cache"
		export MSB_HOME="$SMOKE_MSB_HOME"
		export MSB_BACKEND="local"
		export GIT_CONFIG_GLOBAL="$SMOKE_HOME/.gitconfig"
		export GIT_CONFIG_NOSYSTEM="1"
		export GOPATH="$SMOKE_HOME/go"
		export GOMODCACHE="$SMOKE_HOME/go/pkg/mod"
		export GOCACHE="$SMOKE_HOME/.cache/go-build"
		export GOENV="$SMOKE_HOME/.config/go/env"
		export GOTMPDIR="$WORK_ROOT/go-tmp"
		export GOTELEMETRY="off"
		export PATH="$SMOKE_PATH"
		unset MSB_PATH MSB_LIBKRUNFW_PATH OPENAI_COMPATIBLE_API_KEY MISTRAL_API_KEY OPENAI_API_KEY GITHUB_TOKEN GH_TOKEN CONTEXT7_API_KEY WORKSPACE_DIR CODEBOX_RUNTIME CODEBOX_AGENT CODEBOX_ISOLATION CODEBOX_NETWORK CODEBOX_CREDENTIAL_STORE
		"$@"
	)
}

cleanup() {
	status=$?
	if [ -d "$WORK_ROOT" ]; then
		for proj in "$SMOKE_PROJECT" "$SMOKE_PI_PROJECT"; do
			if [ -n "$proj" ] && [ -d "$proj" ] && [ -n "$CANDIDATE_BIN" ] && [ -x "$CANDIDATE_BIN" ]; then
				(
					cd "$proj"
					run_isolated "$CANDIDATE_BIN" clean --runtime microsandbox >/dev/null 2>&1 || true
				)
			fi
		done
		chmod -R u+w "$WORK_ROOT" 2>/dev/null || true
		rm -rf "$WORK_ROOT"
	fi
	exit "$status"
}
trap cleanup EXIT

record_result() {
	step_id=$1
	step_name=$2
	step_status=$3
	step_detail=$4
	printf '%s\t%s\t%s\t%s\n' "$step_id" "$step_name" "$step_status" "$step_detail" >> "$RESULTS_FILE"
}

# Rédaction littérale (hors regex) des chemins hôtes, du nom d'utilisateur et
# des marqueurs synthétiques.
redact_text() {
	awk \
		-v work_root="$WORK_ROOT" \
		-v orig_home="$ORIGINAL_HOME" \
		-v orig_user="$ORIGINAL_USER" \
		-v syn_key="$SYNTHETIC_KEY" \
		-v syn_canary="$SYNTHETIC_DOTENV_CANARY" \
		'
		function replace_all(str, needle, repl,    idx, out) {
			if (needle == "") return str
			out = ""
			while ((idx = index(str, needle)) > 0) {
				out = out substr(str, 1, idx - 1) repl
				str = substr(str, idx + length(needle))
			}
			return out str
		}
		{
			line = $0
			line = replace_all(line, work_root, "<SMOKE_TMP>")
			if (orig_home != "" && orig_home != "/") {
				line = replace_all(line, orig_home, "<HOST_HOME>")
			}
			line = replace_all(line, syn_key, "<REDACTED_SYNTHETIC_KEY>")
			line = replace_all(line, syn_canary, "<REDACTED_CANARY>")
			if (orig_user != "" && orig_user != "root" && orig_user != "inconnu") {
				line = replace_all(line, "/" orig_user "/", "/<USER>/")
			}
			print line
		}
		'
}

# Exécute une commande dans un vrai PTY 30x90 via python3, envoie un script
# shell au processus interactif et vérifie la sortie attendue.
run_pty_shell_probe() {
	probe_dir=$1
	probe_cmd=$2
	probe_expect=$3
	(
		cd "$probe_dir"
		run_isolated python3 - "$CANDIDATE_BIN" "$probe_cmd" "$probe_expect" <<'PY'
import errno
import fcntl
import os
import pty
import select
import struct
import subprocess
import sys
import termios
import time

bin_path, guest_cmd, expect = sys.argv[1], sys.argv[2], sys.argv[3]
master, slave = pty.openpty()
try:
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 90, 0, 0))
    # Conserver `slave` ouvert côté parent jusqu'à la fin de la vidange du
    # tampon maître : sous macOS (XNU), fermer le dernier descripteur esclave
    # dès la sortie de l'enfant déclenche ttyclose()/ttyflush() et peut perdre
    # la sortie non lue ou renvoyer EOF avant que waitpid() ne récolte l'enfant.
    proc = subprocess.Popen(
        [bin_path, "shell", "--runtime", "microsandbox"],
        stdin=slave,
        stdout=slave,
        stderr=slave,
        close_fds=True,
    )

    chunks = []
    # Laisser le shell invité s'initialiser avant d'envoyer les commandes tout
    # en vidant les éventuelles sorties d'accueil.
    warmup_until = time.monotonic() + 0.5
    while time.monotonic() < warmup_until and proc.poll() is None:
        r, _, _ = select.select([master], [], [], min(0.05, max(0.0, warmup_until - time.monotonic())))
        if r:
            try:
                data = os.read(master, 4096)
                if not data:
                    break
                chunks.append(data)
            except OSError as exc:
                if exc.errno == errno.EIO:
                    break
                if exc.errno in (errno.EAGAIN, errno.EINTR):
                    continue
                raise

    if proc.poll() is None:
        payload = (guest_cmd + "; exit $?\n").encode("utf-8")
        view = memoryview(payload)
        while view:
            try:
                written = os.write(master, view)
            except OSError as exc:
                if exc.errno in (errno.EAGAIN, errno.EINTR):
                    continue
                if exc.errno == errno.EIO:
                    break
                raise
            if written <= 0:
                break
            view = view[written:]

    deadline = time.monotonic() + 90.0
    while time.monotonic() < deadline:
        r, _, _ = select.select([master], [], [], 0.2)
        if r:
            try:
                data = os.read(master, 4096)
                if not data:
                    break
                chunks.append(data)
            except OSError as exc:
                if exc.errno == errno.EIO:
                    break
                if exc.errno in (errno.EAGAIN, errno.EINTR):
                    continue
                raise
        if proc.poll() is not None:
            # Drainer le reste de la sortie tant que `slave` reste ouvert.
            while True:
                r2, _, _ = select.select([master], [], [], 0.05)
                if not r2:
                    break
                try:
                    data = os.read(master, 4096)
                    if not data:
                        break
                    chunks.append(data)
                except OSError as exc:
                    if exc.errno in (errno.EIO, errno.EAGAIN):
                        break
                    if exc.errno == errno.EINTR:
                        continue
                    raise
            break

    if proc.poll() is None:
        remaining = max(0.1, min(5.0, deadline - time.monotonic()))
        try:
            proc.wait(timeout=remaining)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
            sys.stderr.write("expiration du délai d'attente sur codebox shell --runtime microsandbox\n")
            sys.exit(1)

    output = b"".join(chunks).decode("utf-8", errors="replace")
    sys.stdout.write(output)
    if proc.returncode != 0:
        sys.stderr.write(f"codebox shell --runtime microsandbox a retourné le code {proc.returncode}\n")
        sys.exit(proc.returncode or 1)
    if expect not in output:
        sys.stderr.write(f"marqueur attendu introuvable dans la sortie PTY : {expect!r}\n")
        sys.exit(1)
finally:
    if slave >= 0:
        os.close(slave)
    os.close(master)
PY
	)
}

run_s5_microvm_lifecycle() {
	s5_rc=0
	(
		cd "$SMOKE_PROJECT" && \
		run_isolated "$CANDIDATE_BIN" start --runtime microsandbox && \
		run_isolated "$CANDIDATE_BIN" workspace status >"$WORK_ROOT/s5-ws-status.out" && \
		grep -Fq ".env" "$WORK_ROOT/s5-ws-status.out" && \
		run_pty_shell_probe "$SMOKE_PROJECT" \
			"stty size && cat /workspace/README.md && test ! -e /workspace/.env && printf '%s\n' '$SMOKE_MARKER' > /workspace/smoke-marker && printf 'SMOKE_PTY_OK:%s\n' '$SMOKE_MARKER'" \
			"SMOKE_PTY_OK:$SMOKE_MARKER" >"$WORK_ROOT/s5-pty-1.out" && \
		grep -Fq "30 90" "$WORK_ROOT/s5-pty-1.out" && \
		grep -Fq "smoke-readme" "$WORK_ROOT/s5-pty-1.out" && \
		run_isolated "$CANDIDATE_BIN" stop --runtime microsandbox && \
		run_isolated "$CANDIDATE_BIN" restart --runtime microsandbox && \
		run_pty_shell_probe "$SMOKE_PROJECT" \
			"cat /workspace/smoke-marker && test ! -e /workspace/.env && printf 'SMOKE_PERSIST_OK:%s\n' '$SMOKE_MARKER'" \
			"SMOKE_PERSIST_OK:$SMOKE_MARKER" >"$WORK_ROOT/s5-pty-2.out" && \
		run_isolated "$CANDIDATE_BIN" workspace export --out "$WORK_ROOT/smoke-export.patch" && \
		test -s "$WORK_ROOT/smoke-export.patch" && \
		grep -Fq "$SMOKE_MARKER" "$WORK_ROOT/smoke-export.patch"
	) || s5_rc=$?

	# Nettoyer la sandbox séparément sans jamais masquer un échec précédent.
	clean_rc=0
	(
		cd "$SMOKE_PROJECT" && run_isolated "$CANDIDATE_BIN" clean --runtime microsandbox
	) || clean_rc=$?

	if [ "$s5_rc" -ne 0 ]; then
		return "$s5_rc"
	fi
	return "$clean_rc"
}

run_s6_guest_agents() {
	SMOKE_PI_PROJECT="$WORK_ROOT/project-pi"
	mkdir -p "$SMOKE_PI_PROJECT"
	(
		cd "$SMOKE_PI_PROJECT" && \
		run_isolated git init -q && \
		printf 'smoke-pi-readme\n' > README.md && \
		run_isolated git add README.md && \
		run_isolated git commit -q -m "init"
	) || return 1

	s6_rc=0
	(
		cd "$SMOKE_PI_PROJECT" && \
		run_isolated "$CANDIDATE_BIN" init --root "$SMOKE_PI_PROJECT" --runtime microsandbox --isolation full --agent pi --yes && \
		run_isolated "$CANDIDATE_BIN" start --runtime microsandbox && \
		run_pty_shell_probe "$SMOKE_PI_PROJECT" \
			"pi --version && printf 'SMOKE_PI_%s\n' 'OK'" \
			"SMOKE_PI_OK"
	) || s6_rc=$?

	clean_rc=0
	(
		cd "$SMOKE_PI_PROJECT" && run_isolated "$CANDIDATE_BIN" clean --runtime microsandbox
	) || clean_rc=$?

	if [ "$s6_rc" -ne 0 ]; then
		return "$s6_rc"
	fi
	return "$clean_rc"
}

GIT_SHA=$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo "inconnu")
OS_VERSION="$HOST_OS"
if [ "$HOST_OS" = "Darwin" ] && command -v sw_vers >/dev/null 2>&1; then
	OS_VERSION="macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion))"
fi

CANDIDATE_VERSION="indisponible"
FAILURES=0

# --- S1 : Inventaire du binaire candidat ---
if [ "$DRY_RUN" -eq 1 ]; then
	if [ -n "$BINARY_ARG" ]; then
		CANDIDATE_BIN=$BINARY_ARG
		CANDIDATE_VERSION=$(run_isolated "$CANDIDATE_BIN" version 2>&1 | tr '\n' ' ' | sed 's/  */ /g' || echo "indisponible")
		record_result "S1" "Inventaire du binaire candidat" "SIMULATION" "Binaire fourni utilisé ($CANDIDATE_VERSION)"
	else
		record_result "S1" "Inventaire du binaire candidat" "SIMULATION" "Compilerait ./cmd/codebox dans un dossier temporaire isolé"
	fi
else
	if [ -n "$BINARY_ARG" ]; then
		CANDIDATE_BIN=$BINARY_ARG
	else
		CANDIDATE_BIN="$WORK_ROOT/codebox"
		if ! (cd "$APPS_CODEBOX" && run_go_isolated env CGO_ENABLED=1 go build -o "$CANDIDATE_BIN" ./cmd/codebox) >"$LOG_DIR/s1-build.log" 2>&1; then
			record_result "S1" "Inventaire du binaire candidat" "ÉCHEC" "Échec de go build ./cmd/codebox"
			FAILURES=$((FAILURES + 1))
			CANDIDATE_BIN=""
		fi
	fi
	if [ -n "$CANDIDATE_BIN" ] && [ -x "$CANDIDATE_BIN" ]; then
		CANDIDATE_VERSION=$(run_isolated "$CANDIDATE_BIN" version 2>&1 | tr '\n' ' ' | sed 's/  */ /g' || echo "indisponible")
		record_result "S1" "Inventaire du binaire candidat" "SUCCÈS" "$CANDIDATE_VERSION"
	fi
fi

# --- S2 : Installateur POSIX pipé + contrôle kqueue macOS ---
if [ "$SKIP_INSTALLER" -eq 1 ]; then
	record_result "S2" "Installateur POSIX pipé et kqueue macOS" "IGNORÉ" "Ignoré via --skip-installer"
elif [ "$DRY_RUN" -eq 1 ]; then
	record_result "S2" "Installateur POSIX pipé et kqueue macOS" "SIMULATION" "Exécuterait sh apps/codebox/tests/installers/test-posix.sh"
else
	if (
		export HOME="$SMOKE_HOME"
		export XDG_CONFIG_HOME="$SMOKE_HOME/.config"
		export XDG_DATA_HOME="$SMOKE_HOME/.local/share"
		export XDG_STATE_HOME="$SMOKE_HOME/.local/state"
		export XDG_CACHE_HOME="$SMOKE_HOME/.cache"
		export PATH="$SMOKE_PATH"
		sh "$APPS_CODEBOX/tests/installers/test-posix.sh"
	) >"$LOG_DIR/s2-installer.log" 2>&1; then
		record_result "S2" "Installateur POSIX pipé et kqueue macOS" "SUCCÈS" "test-posix.sh réussi (contrôle kqueue sur fd 0 inclus)"
	else
		record_result "S2" "Installateur POSIX pipé et kqueue macOS" "ÉCHEC" "Échec de test-posix.sh (voir extrait rédigé)"
		FAILURES=$((FAILURES + 1))
	fi
fi

# --- S3 : Parcours PTY sur le vrai binaire (apps/codebox/tests/e2e) ---
if [ "$DRY_RUN" -eq 1 ]; then
	if [ -d "$APPS_CODEBOX/tests/e2e" ]; then
		record_result "S3" "Parcours PTY sur le vrai binaire" "SIMULATION" "Exécuterait go -C apps/codebox test -v -count=1 ./tests/e2e"
	else
		record_result "S3" "Parcours PTY sur le vrai binaire" "SIMULATION" "apps/codebox/tests/e2e absent de ce checkout"
	fi
elif [ ! -d "$APPS_CODEBOX/tests/e2e" ] || ! command -v go >/dev/null 2>&1; then
	record_result "S3" "Parcours PTY sur le vrai binaire" "IGNORÉ" "Chaîne Go ou suite apps/codebox/tests/e2e absente"
else
	if run_go_isolated go -C "$APPS_CODEBOX" test -v -count=1 ./tests/e2e >"$LOG_DIR/s3-e2e-pty.log" 2>&1; then
		record_result "S3" "Parcours PTY sur le vrai binaire" "SUCCÈS" "go test ./tests/e2e réussi sur macOS"
	else
		record_result "S3" "Parcours PTY sur le vrai binaire" "ÉCHEC" "Échec de go test ./tests/e2e"
		FAILURES=$((FAILURES + 1))
	fi
fi

# --- S4 : Garde lecture seule de doctor + init isolé + non-chargement .env ---
if [ "$DRY_RUN" -eq 1 ]; then
	record_result "S4" "Garde doctor, init isolé et exclusion .env" "SIMULATION" "Vérifierait que doctor laisse MSB_HOME vide intact, que init crée le manifeste et que .env est ignoré"
elif [ -z "$CANDIDATE_BIN" ] || [ ! -x "$CANDIDATE_BIN" ]; then
	record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "Aucun binaire candidat disponible après S1"
	FAILURES=$((FAILURES + 1))
else
	SMOKE_PROJECT="$WORK_ROOT/project"
	mkdir -p "$SMOKE_PROJECT"
	(
		cd "$SMOKE_PROJECT" && \
		run_isolated git init -q && \
		printf 'smoke-readme\n' > README.md && \
		printf 'OPENAI_COMPATIBLE_API_KEY=%s\nCODEBOX_RUNTIME=dotenv-invalid-runtime\n' "$SYNTHETIC_DOTENV_CANARY" > .env && \
		chmod 600 .env && \
		run_isolated git add README.md && \
		run_isolated git commit -q -m "init"
	)

	s4_ok=1
	if (cd "$SMOKE_PROJECT" && run_isolated "$CANDIDATE_BIN" doctor --runtime microsandbox) >"$LOG_DIR/s4-doctor.log" 2>&1; then
		s4_ok=0
		record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "doctor --runtime microsandbox a réussi à tort sur un MSB_HOME vide"
		FAILURES=$((FAILURES + 1))
	elif [ -n "$(ls -A "$SMOKE_MSB_HOME" 2>/dev/null || true)" ]; then
		s4_ok=0
		record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "doctor --runtime microsandbox a modifié un MSB_HOME vide"
		FAILURES=$((FAILURES + 1))
	fi

	if [ "$s4_ok" -eq 1 ]; then
		if ! (cd "$SMOKE_PROJECT" && run_isolated "$CANDIDATE_BIN" auth add openai-compatible --stdin --fallback) <<<"$SYNTHETIC_KEY" >"$LOG_DIR/s4-auth.log" 2>&1; then
			s4_ok=0
			record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "Échec de auth add openai-compatible --stdin --fallback"
			FAILURES=$((FAILURES + 1))
		fi
	fi
	if [ "$s4_ok" -eq 1 ]; then
		if ! (cd "$SMOKE_PROJECT" && run_isolated "$CANDIDATE_BIN" init --root "$SMOKE_PROJECT" --runtime microsandbox --isolation full --yes) >"$LOG_DIR/s4-init.log" 2>&1; then
			s4_ok=0
			record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "Échec de codebox init --yes"
			FAILURES=$((FAILURES + 1))
		fi
	fi
	if [ "$s4_ok" -eq 1 ]; then
		if grep -Fq "$SYNTHETIC_DOTENV_CANARY" "$LOG_DIR/s4-doctor.log" "$LOG_DIR/s4-init.log" 2>/dev/null || grep -Fq "dotenv-invalid-runtime" "$LOG_DIR/s4-doctor.log" 2>/dev/null; then
			s4_ok=0
			record_result "S4" "Garde doctor, init isolé et exclusion .env" "ÉCHEC" "Le fichier .env a fuité ou a été chargé"
			FAILURES=$((FAILURES + 1))
		fi
	fi
	if [ "$s4_ok" -eq 1 ]; then
		record_result "S4" "Garde doctor, init isolé et exclusion .env" "SUCCÈS" "doctor lecture seule sur MSB_HOME vide, manifeste créé, .env ignoré"
	fi
fi

# --- S5 : MicroVM libkrun réelle avec le binaire candidat (obligatoire) ---
if [ "$DRY_RUN" -eq 1 ]; then
	record_result "S5" "MicroVM libkrun, espace scellé, PTY 30x90, restart et export" "SIMULATION" "Exécuterait start, workspace status, codebox shell en PTY 30x90, stop/restart, persistance, workspace export et clean"
elif [ -z "$CANDIDATE_BIN" ] || [ ! -x "$CANDIDATE_BIN" ] || [ -z "$SMOKE_PROJECT" ] || [ ! -d "$SMOKE_PROJECT" ]; then
	record_result "S5" "MicroVM libkrun, espace scellé, PTY 30x90, restart et export" "ÉCHEC" "Contrôle matériel obligatoire impossible : binaire candidat ou projet isolé absent"
	FAILURES=$((FAILURES + 1))
else
	s5_status=0
	run_s5_microvm_lifecycle >"$LOG_DIR/s5-microvm.log" 2>&1 || s5_status=$?
	if [ "$s5_status" -eq 0 ]; then
		record_result "S5" "MicroVM libkrun, espace scellé, PTY 30x90, restart et export" "SUCCÈS" "Démarrage libkrun, exclusion .env, PTY 30x90, redémarrage, export et nettoyage vérifiés"
	else
		record_result "S5" "MicroVM libkrun, espace scellé, PTY 30x90, restart et export" "ÉCHEC" "Échec du cycle de vie microVM (code $s5_status ; voir extrait rédigé)"
		FAILURES=$((FAILURES + 1))
	fi
fi

# --- S6 : Optionnel (--with-guest-agents) : agent invité Pi en projet isolé ---
if [ "$WITH_GUEST_AGENTS" -eq 0 ]; then
	record_result "S6" "Agents invités réseau (--with-guest-agents)" "IGNORÉ" "Optionnel via --with-guest-agents"
elif [ "$DRY_RUN" -eq 1 ]; then
	record_result "S6" "Agents invités réseau (--with-guest-agents)" "SIMULATION" "Exécuterait un projet isolé avec --agent pi (init, start, pi --version en PTY, clean)"
elif [ -z "$CANDIDATE_BIN" ] || [ ! -x "$CANDIDATE_BIN" ]; then
	record_result "S6" "Agents invités réseau (--with-guest-agents)" "ÉCHEC" "Binaire candidat indisponible pour le contrôle --with-guest-agents"
	FAILURES=$((FAILURES + 1))
else
	s6_status=0
	run_s6_guest_agents >"$LOG_DIR/s6-guest-agents.log" 2>&1 || s6_status=$?
	if [ "$s6_status" -eq 0 ]; then
		record_result "S6" "Agents invités réseau (--with-guest-agents)" "SUCCÈS" "Projet isolé Pi démarré, pi --version vérifié en PTY et nettoyé"
	else
		record_result "S6" "Agents invités réseau (--with-guest-agents)" "ÉCHEC" "Échec du contrôle agents invités (code $s6_status ; voir extrait rédigé)"
		FAILURES=$((FAILURES + 1))
	fi
fi

VERDICT="GO"
if [ "$DRY_RUN" -eq 1 ]; then
	VERDICT="SIMULATION (aucune microVM exécutée)"
elif [ "$FAILURES" -gt 0 ]; then
	VERDICT="NO-GO ($FAILURES étape(s) en échec)"
fi

generate_report() {
	cat <<EOF
### Rapport de fumée pré-release macOS Apple Silicon

- **Commit :** \`$GIT_SHA\`
- **Hôte :** $OS_VERSION (\`$HOST_OS/$HOST_ARCH\`)
- **Candidat :** $CANDIDATE_VERSION
- **Isolation :** \`HOME\` + \`MSB_HOME\` temporaires + Trousseau scellé (poste hôte intact)
- **Verdict :** **$VERDICT**

| Étape | Contrôle | Résultat | Détail |
| --- | --- | --- | --- |
EOF
	while IFS="$(printf '\t')" read -r sid sname sstatus sdetail; do
		printf '| %s | %s | **%s** | %s |\n' "$sid" "$sname" "$sstatus" "$sdetail"
	done < "$RESULTS_FILE"

	if [ "$FAILURES" -gt 0 ]; then
		printf '\n<details><summary>Extraits rédigés des journaux en échec</summary>\n\n'
		for lf in "$LOG_DIR"/*.log; do
			[ -f "$lf" ] || continue
			printf '#### %s\n```\n' "$(basename "$lf")"
			tail -n 30 "$lf"
			printf '```\n\n'
		done
		printf '</details>\n'
	fi
}

REDACTED_REPORT=$(generate_report | redact_text)

if [ -n "$REPORT_PATH" ]; then
	printf '%s\n' "$REDACTED_REPORT" > "$REPORT_PATH"
else
	printf '%s\n' "$REDACTED_REPORT"
fi

[ "$FAILURES" -eq 0 ]
