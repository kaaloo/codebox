#!/bin/sh
set -eu

REPOSITORY='etalab-ia/codebox'
RELEASE_PAGE="https://github.com/$REPOSITORY/releases/latest"
RELEASE_PREFIX="https://github.com/$REPOSITORY/releases/tag/"
DOWNLOAD_PREFIX="https://github.com/$REPOSITORY/releases/download"
SUPPORTED_HOSTS='macOS Apple Silicon, Linux arm64, and Linux x64 (Windows: use install.ps1)'
# Overridable only so the installer test suite can simulate a NixOS host;
# on real systems these files are created by NixOS itself.
NIXOS_MARKER=${CODEBOX_NIXOS_MARKER:-/etc/NIXOS}
NIX_LD_LOADER=${CODEBOX_NIX_LD_LOADER:-/run/current-system/sw/share/nix-ld/lib/ld.so}

die() {
	printf 'codebox: %s\n' "$1" >&2
	exit 1
}

system=$(uname -s) || die 'unable to detect operating system'
machine=$(uname -m) || die 'unable to detect machine architecture'
case "$system:$machine" in
	Darwin:arm64|Darwin:aarch64)
		asset='codebox-darwin-arm64'
		platform='macOS, Apple Silicon'
		;;
	Darwin:*)
		die "codebox does not support this machine (macOS Intel).
Supported hosts: $SUPPORTED_HOSTS."
		;;
	Linux:x86_64|Linux:amd64)
		asset='codebox-linux-x64'
		platform='Linux x64'
		;;
	Linux:arm64|Linux:aarch64)
		asset='codebox-linux-arm64'
		platform='Linux arm64'
		;;
	Linux:*)
		die "codebox does not support this machine ($system/$machine).
Supported hosts: $SUPPORTED_HOSTS."
		;;
	*)
		die "codebox does not support this machine ($system).
Supported hosts: $SUPPORTED_HOSTS."
		;;
esac

# NixOS has no standard glibc loader (/lib64/ld-linux-...): without nix-ld,
# codebox AND the Microsandbox runtime it downloads would die on the stub-ld
# error. Fail before downloading, with the fix instead of the cryptic error.
# The marker is the ld.so symlink that programs.nix-ld.enable creates; it
# also covers equivalent setups that provide that loader.
if [ "$system" = 'Linux' ] && [ -e "$NIXOS_MARKER" ] && [ ! -e "$NIX_LD_LOADER" ]; then
	die "NixOS detected without a compatible dynamic loader (nix-ld).
codebox binaries and the Microsandbox runtime are dynamically linked against glibc
and cannot run directly on NixOS.
Enable nix-ld in your configuration (configuration.nix):
  programs.nix-ld.enable = true;
then apply it:
  sudo nixos-rebuild switch
Log out and log back in (once), then re-run this installer.
Details: https://nix.dev/permalink/stub-ld"
fi

if [ -z "${HOME:-}" ]; then
	die 'HOME is not set; cannot choose an installation directory.'
fi
install_dir="$HOME/.local/bin"
# The same path relative to $HOME, for the recovery commands printed for the
# user: tilde expansion (~/...) survives a HOME containing spaces or shell
# metacharacters, which an interpolated absolute path would not.
install_dir_rel="${install_dir#"$HOME"/}"
mkdir -p "$install_dir" || die "cannot create $install_dir; choose a writable directory."
tmp_dir=$(mktemp -d "$install_dir/.codebox-install.XXXXXX") || die "cannot create a temporary directory under $install_dir"
trap 'rm -rf "$tmp_dir"' 0
# Une interruption (Ctrl-C) doit passer par le même bloc de reprise qu'un échec
# de l'assistant : sortir directement sur le signal priverait l'utilisateur de
# la commande de reprise, alors que c'est le cas le plus fréquent.
interrupted=0
trap 'interrupted=1' HUP INT TERM

target="$install_dir/codebox"
backup="$install_dir/codebox.previous"
if [ -L "$target" ]; then
	die "$target is a symbolic link; refusing to replace it."
fi
if [ -e "$target" ] && [ ! -f "$target" ]; then
	die "$target is not a regular file; refusing to replace it."
fi
# Le même garde-fou pour le retour arrière : un `codebox.previous` qui serait
# un répertoire ferait déplacer la sauvegarde À L'INTÉRIEUR de lui, et le
# binaire précédent deviendrait introuvable sans aucun signalement.
if [ -e "$backup" ] && [ ! -f "$backup" ]; then
	die "$backup is not a regular file; refusing to save rollback copy, move it aside first."
fi
had_target=0
previous_version=''
if [ -f "$target" ]; then
	had_target=1
	previous_version=$("$target" version 2>/dev/null | awk '$1 == "version:" { print $2; exit }') || previous_version=''
	previous_version=${previous_version#v}
fi

command -v curl >/dev/null 2>&1 || die 'curl is required to download release files.'
release_url=$(curl --fail --silent --show-error --location --output /dev/null --write-out '%{url_effective}' "$RELEASE_PAGE") || die 'failed to resolve the latest stable GitHub release'
case "$release_url" in
	"$RELEASE_PREFIX"*) tag=${release_url#"$RELEASE_PREFIX"} ;;
	*) die "unexpected release URL: $release_url" ;;
esac
printf '%s\n' "$tag" | grep -Eq '^codebox-v?[0-9]+\.[0-9]+\.[0-9]+([.-][A-Za-z0-9.-]+)?$' || die "unexpected release tag: $tag"
version=${tag#codebox-}
version=${version#v}

printf 'Installing codebox\n\n'

download() {
	url=$1
	destination=$2
	if ! curl --fail --silent --show-error --location --output "$destination" "$url"; then
		# La release existe (l'étiquette vient d'être résolue) mais l'asset
		# manque : cas typique d'une release dont les binaires ne sont pas
		# encore publiés. Un dump d'URL brut n'apprend rien à l'utilisateur ;
		# lui dire quoi faire.
		die "download failed: $url
Release $tag exists, but this file is not available there (yet).
If the release was just announced, its binaries may still be publishing: try again in a few minutes.
Otherwise, check the release files: $RELEASE_PREFIX$tag"
	fi
	[ -s "$destination" ] || die "empty download: $url"
}

download "$DOWNLOAD_PREFIX/$tag/$asset" "$tmp_dir/$asset"
download "$DOWNLOAD_PREFIX/$tag/SHA256SUMS" "$tmp_dir/SHA256SUMS"
printf '  ✓ Downloaded version %s (%s)\n' "$version" "$platform"

expected=$(awk -v asset="$asset" '
	{
		name = $2
		sub(/^\*/, "", name)
		if (name == asset) {
			count++
			hash = $1
		}
	}
	END {
		if (count != 1) exit 1
		print hash
	}
' "$tmp_dir/SHA256SUMS") || die "SHA256SUMS does not contain exactly one entry for $asset"
case "$expected" in
	*[!0123456789abcdefABCDEF]*|'') die "invalid checksum entry for $asset" ;;
esac
[ "${#expected}" -eq 64 ] || die "invalid checksum length for $asset"

if command -v sha256sum >/dev/null 2>&1; then
	hash_output=$(sha256sum "$tmp_dir/$asset") || die 'sha256sum failed'
elif command -v shasum >/dev/null 2>&1; then
	hash_output=$(shasum -a 256 "$tmp_dir/$asset") || die 'shasum failed'
else
	die 'no SHA-256 tool found (sha256sum or shasum is required)'
fi
actual=$(printf '%s\n' "$hash_output" | awk '{print $1}' | tr '[:upper:]' '[:lower:]')
expected=$(printf '%s' "$expected" | tr '[:upper:]' '[:lower:]')
if [ "$actual" != "$expected" ]; then
	printf 'codebox: checksum mismatch for %s; existing installation left unchanged.\n' "$asset" >&2
	exit 1
fi
printf '  ✓ Integrity verified\n'

chmod 0755 "$tmp_dir/$asset" || die 'failed to mark verified binary executable'
if [ -e "$target" ]; then
	cp -p "$target" "$tmp_dir/codebox.previous" || die 'failed to preserve the current binary for rollback'
	mv -f "$tmp_dir/codebox.previous" "$backup" || die 'failed to save rollback binary; existing installation left unchanged'
fi
mv -f "$tmp_dir/$asset" "$target" || die "failed to replace $target; the previous binary remains available"
printf '  ✓ Installed to ~/.local/bin/codebox\n'
if [ "$had_target" -eq 1 ]; then
	if [ -n "$previous_version" ] && [ "$previous_version" != "$version" ]; then
		printf '  ✓ Upgraded codebox from %s to %s\n' "$previous_version" "$version"
	else
		printf '  ✓ Replaced existing installation with codebox %s\n' "$version"
	fi
fi
printf '\n'

# PATH avant le setup : sinon le message de fin de l'assistant renvoie vers une
# commande introuvable dans un nouveau terminal.
case ":${PATH:-}:" in
	*":$install_dir:"*) ;;
	*)
		shell_name=$(basename "${SHELL:-}" 2>/dev/null || printf 'sh')
		# Printed literally to the user; the single quotes are intentional.
		# shellcheck disable=SC2016
		path_line='export PATH="$HOME/.local/bin:$PATH"'
		# ~/.zshenv pour zsh (fichier lu par tous les shells zsh) ; repli POSIX
		# pour les autres shells, y compris un SHELL vide (inconnu), qu'il ne
		# faut pas traiter comme zsh.
		# The tilde is displayed as-is and stripped by the ${path_file#\~/} below.
		# shellcheck disable=SC2088
		case "$shell_name" in
			zsh) path_file='~/.zshenv' ;;
			bash)
				# Bash ne lit pas le même fichier selon le type de shell, et le
				# type dépend de la plateforme : un Terminal macOS ouvre un
				# shell de connexion (~/.bash_profile, avec repli sur
				# ~/.profile), un terminal Linux ouvre un shell interactif non
				# connecté (~/.bashrc). On ne vise que le fichier que les
				# nouveaux terminaux de cette plateforme lisent vraiment.
				if [ "$system" = 'Darwin' ]; then
					# macOS : fichier de connexion, par ordre de préférence le
					# premier déjà présent. Un ~/.bash_profile créé de zéro
					# masquerait un ~/.profile existant, que bash de connexion
					# ne lirait plus — d'où .profile avant la création.
					if [ -f "$HOME/.bash_profile" ]; then
						path_file='~/.bash_profile'
					elif [ -f "$HOME/.profile" ]; then
						path_file='~/.profile'
					else
						path_file='~/.bash_profile'
					fi
				else
					# Linux : un nouveau terminal est un shell non connecté, qui
					# ne lit QUE ~/.bashrc. Les fichiers de connexion n'y
					# changeraient rien, et ~/.bashrc ne masque rien.
					path_file='~/.bashrc'
				fi
				;;
			*)
				# sh/dash/ksh lisent ~/.profile ; fish et nushell ne le lisent
				# pas, et y écrire un `export` POSIX ne changerait rien pour
				# eux. Mieux vaut ne rien proposer que d'annoncer un ajout
				# sans effet.
				case "$shell_name" in
					sh|dash|ksh|ash) path_file='~/.profile' ;;
					fish|nu|nushell) path_file='' ;;
					*) path_file='' ;;
				esac
				;;
		esac
		if [ -z "$path_file" ]; then
			# Shell non POSIX (fish, nushell) ou inconnu : aucun fichier de
			# démarrage commun à modifier, et un `export` POSIX n'y aurait pas
			# d'effet. On laisse le message non interactif ci-dessous donner la
			# ligne à exécuter, sans prétendre l'avoir installée.
			path_target=''
		else
			path_target="$HOME/${path_file#\~\/}"
		fi
		# On ne modifie le profil que si l'on peut poser la question : un
		# script non interactif ne doit jamais éditer un fichier de shell.
		if [ -z "$path_target" ]; then
			can_prompt=0
		elif [ -t 0 ]; then
			can_prompt=1
		elif ( : < /dev/tty ) 2>/dev/null; then
			can_prompt=1
		else
			can_prompt=0
		fi
		if [ "$can_prompt" -eq 1 ]; then
			printf '~/.local/bin is not in your PATH: the codebox command\n'
			printf 'will not be found in a new terminal.\n'
			printf 'Add the following line to %s? (Y/n)\n' "$path_file"
			printf '  %s\n\n' "$path_line"
			# Une lecture qui échoue (Ctrl-D, /dev/tty devenu illisible) ne
			# vaut pas acceptation : c'est un refus, jamais un « oui » implicite.
			answer=''
			read_ok=0
			if [ -t 0 ]; then
				read -r answer && read_ok=1
			else
				read -r answer < /dev/tty && read_ok=1
			fi
			if [ "$read_ok" -eq 0 ]; then
				printf 'Could not read response: %s was not modified.\n\n' "$path_file"
				answer='n'
			fi
			case "$answer" in
				''|o|O|y|Y)
					# Comparer la ligne EXACTE, pas le mot « codebox » : un alias
					# ou un commentaire qui le mentionne donnerait un faux positif
					# et la ligne ne serait jamais ajoutée.
					if [ -f "$path_target" ] && grep -qxF "$path_line" "$path_target" 2>/dev/null; then
						# Déjà ajoutée par une installation précédente : réinstaller
						# ne doit pas empiler la même ligne (chaque nouveau shell
						# préfixerait alors le PATH une fois de plus).
						printf 'The line is already present in %s.\n\n' "$path_file"
					else
						# Une modification de profil ratée (fichier en lecture
						# seule, montage en lecture seule, permission) ne doit pas
						# faire échouer l'installation : le binaire est déjà en
						# place et l'assistant doit encore démarrer. On retombe sur
						# le message « ligne non ajoutée », qui donne la commande
						# à exécuter dans la session courante.
						if {
							printf '\n# codebox\n'
							printf '%s\n' "$path_line"
						} >> "$path_target" 2>/dev/null; then
							printf 'Added the line to %s.\n\n' "$path_file"
						else
							printf 'Could not update %s.\n\n' "$path_file"
							printf 'Line not added. For this terminal, run:\n  %s\n\n' "$path_line"
						fi
					fi
					;;
				*)
					printf 'Line not added. For this terminal, run:\n  %s\n\n' "$path_line"
					;;
			esac
		else
			printf '~/.local/bin is not in your PATH: the codebox command\n'
			printf 'will not be found in a new terminal.\n'
			printf 'For this terminal, run:\n  %s\n\n' "$path_line"
		fi
		;;
esac

setup_complete=0
if "$target" setup --check-complete; then
	setup_complete=1
fi
if [ "$setup_complete" -eq 1 ]; then
	printf 'Existing configuration kept. Run "codebox" in a project directory to start.\n'
	exit 0
fi

# Le premier parcours interactif (6 étapes) exige un terminal sur l'entrée et la
# sortie standard. En mode non interactif (script, redirection, CI), on laisse le
# binaire prêt et on indique la commande à lancer dans un projet.
can_launch_interactive=0
if [ -t 1 ]; then
	if [ -t 0 ] || ( : < /dev/tty ) 2>/dev/null; then
		can_launch_interactive=1
	fi
fi
if [ "$can_launch_interactive" -ne 1 ]; then
	printf 'codebox is installed. Open a terminal in a project directory and run:\n'
	printf '  ~/%s/codebox\n' "$install_dir_rel"
	exit 0
fi

printf 'Starting setup...\n\n'
setup_status=0
if [ ! -t 0 ] && ( : < /dev/tty ) 2>/dev/null; then
	# Lancé depuis un tube (curl | sh) : l'entrée standard est le tube épuisé,
	# on réattache le périphérique PTY réel porté par stdout plutôt que /dev/tty
	# (sur macOS, kqueue refuse /dev/tty avec EINVAL / os error 22).
	tty_input='/dev/tty'
	tty_dev=''
	{ tty_dev=$(tty <&3 2>/dev/null || true); } 3>&1
	if [ -n "$tty_dev" ] && [ "$tty_dev" != '/dev/tty' ] && [ -c "$tty_dev" ] && ( : < "$tty_dev" ) 2>/dev/null; then
		tty_input="$tty_dev"
	fi
	"$target" < "$tty_input" || setup_status=$?
else
	"$target" || setup_status=$?
fi
if [ "$setup_status" -ne 0 ]; then
	setup_done_after=0
	if "$target" setup --check-complete; then
		setup_done_after=1
	fi
	if [ "$setup_done_after" -eq 1 ]; then
		if [ "$interrupted" -eq 1 ]; then
			printf 'codebox is installed and configured; the session was interrupted.\n' >&2
		else
			printf 'codebox is installed and configured, but startup failed.\n' >&2
		fi
		# L'expansion de ~ dans un shell POSIX ne découpe pas sur les espaces et
		# ne réévalue pas les métacaractères de $HOME, tout en restant lisible.
		printf 'Relaunch it anytime: ~/%s/codebox\n' "$install_dir_rel" >&2
	else
		printf 'codebox is installed, but setup is not complete.\n' >&2
		if [ "$interrupted" -eq 1 ]; then
			printf 'Setup was interrupted.\n' >&2
		fi
		printf 'Resume anytime: ~/%s/codebox\n' "$install_dir_rel" >&2
	fi
	if [ -f "$backup" ]; then
		printf 'To roll back to the previous version: mv ~/%s/codebox.previous ~/%s/codebox\n' "$install_dir_rel" "$install_dir_rel" >&2
	fi
	exit "$setup_status"
fi
