# Installation

## Binaire précompilé (recommandé)

Chaque [release](https://github.com/etalab-ia/codebox/releases) publie des binaires pour `darwin-arm64`, `linux-arm64`, `linux-x64`, `windows-x64.exe` et `windows-arm64.exe`, avec un fichier `SHA256SUMS`. macOS Intel n'est pas pris en charge : le SDK Microsandbox ne fournit pas de bibliothèque FFI pour `darwin/amd64`.

Place-toi d'abord dans le dossier de ton projet (`cd mon-projet`), car l'installateur lance directement l'assistant de premier démarrage dans le répertoire courant.

Sur macOS ou Linux :

```sh
cd mon-projet
curl -fsSL https://raw.githubusercontent.com/etalab-ia/codebox/main/scripts/install.sh | sh
```

Dans PowerShell sous Windows :

```powershell
cd mon-projet
irm https://raw.githubusercontent.com/etalab-ia/codebox/main/scripts/install.ps1 | iex
```

Une release n'est publiée qu'une fois tous ses binaires et `SHA256SUMS` téléversés : pendant la construction d'une nouvelle version, l'installateur continue donc de viser la release complète précédente.

L'installateur choisit une seule release stable, télécharge le binaire et `SHA256SUMS` depuis cette même release, puis compare le hash avant de remplacer l'installation. Le binaire est installé sans privilèges élevés sous `~/.local/bin` (macOS/Linux) ou `$env:LOCALAPPDATA\Programs\codebox` (Windows). Une mise à niveau conserve le binaire précédent sous `codebox.previous` (macOS/Linux) ou `codebox.previous.exe` (Windows). Sous Windows, ferme les sessions `codebox` en cours avant la mise à niveau. Si `codebox` échoue au démarrage, restaure le binaire précédent dans le même répertoire ; sous Windows, par exemple : `Copy-Item -LiteralPath "$env:LOCALAPPDATA\Programs\codebox\codebox.previous.exe" -Destination "$env:LOCALAPPDATA\Programs\codebox\codebox.exe" -Force`. L'assistant `codebox` est lancé après l'installation uniquement si la configuration est absente ou interrompue. Une installation déjà configurée affiche la mise à niveau et conserve ses réglages sans rouvrir l'assistant ; l'état est déduit des paramètres durables et de l'absence de journal de reprise, y compris pour une installation antérieure à ce mécanisme. Pour modifier volontairement cette configuration, lancez `codebox setup`.

Pour examiner le script avant de l'exécuter, télécharge-le puis lance-le :

```sh
curl -fsSL https://raw.githubusercontent.com/etalab-ia/codebox/main/scripts/install.sh -o install-codebox.sh
sh install-codebox.sh
```

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/etalab-ia/codebox/main/scripts/install.ps1 -OutFile install-codebox.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File .\install-codebox.ps1
```

La forme Windows en deux étapes passe `-ExecutionPolicy Bypass` uniquement pour le processus PowerShell lancé par cette commande, car la stratégie `Restricted` par défaut bloque les scripts fichiers ; aucune stratégie permanente n'est changée. La forme pipe (`irm ... | iex`) évalue le script en mémoire et n'est pas soumise à la stratégie d'exécution.

Si le répertoire d'installation n'est pas déjà dans `PATH`, l'installateur prévient que la commande ne serait pas trouvée dans un nouveau terminal, puis demande l'autorisation d'ajouter la ligne correspondante au fichier réellement lu par ce terminal :

- zsh : `~/.zshenv` ;
- bash sous macOS : `~/.bash_profile` s'il existe, sinon `~/.profile` (un `~/.bash_profile` n'est jamais créé de zéro, car il masquerait un `~/.profile` existant) ;
- bash sous Linux : `~/.bashrc`, le seul fichier lu par un terminal qui ouvre un shell non connecté ;
- `sh`, `dash`, `ksh`, `ash` : `~/.profile` ;
- fish, nushell et shells inconnus : aucune modification n'est proposée, car un `export` POSIX n'y aurait pas d'effet ; l'installateur affiche la ligne à ajouter au fichier de démarrage de ce shell.

Il attend une réponse ; appuyer sur Entrée accepte, répondre `n` refuse. La modification n'est jamais faite d'office, et une ligne déjà présente n'est pas ajoutée une seconde fois. Une lecture impossible (Ctrl-D) est traitée comme un refus, pas comme une acceptation. Lorsque aucun terminal n'est disponible (script non interactif, `curl … | sh` sans terminal de contrôle), l'installateur ne modifie aucun fichier de profil et se contente d'afficher la ligne à exécuter dans la session courante. Le résultat de l'installation est annoncé avant le lancement de l'assistant, et un assistant interrompu ou un démarrage en échec indique la commande de reprise (`~/.local/bin/codebox`) car le terminal courant n'a pas encore le nouveau `PATH`.

La somme SHA-256 détecte une altération ou un mélange d'assets, mais elle est téléchargée depuis la même release GitHub que le binaire. Les releases des binaires `codebox` ne publient pas d'attestation vérifiée de provenance : cette vérification ne prouve donc pas l'identité de l'éditeur. Les scripts d'installation ne sont pas signés ni attestés non plus ; leur provenance doit être évaluée séparément, par exemple avec la variante téléchargeable ci-dessus.

Les binaires macOS ne sont ni signés ni notariés, et portent une signature ad-hoc (requise pour exécuter un binaire non signé sur Apple Silicon). `curl` ne pose pas l'attribut `com.apple.quarantine`, donc Gatekeeper ne bloque pas ce chemin d'installation ; un téléchargement via navigateur reste à débloquer avec `xattr -d com.apple.quarantine <binaire>`. La notarisation complète exigerait une adhésion Apple Developer et un certificat Developer ID.

## Dépendances du poste

- Une **clé d'au moins une plateforme d'inférence** : plateforme compatible OpenAI (par défaut), Mistral AI ou un serveur local (sans clé API, avec Microsandbox), dans l'environnement ou dans le trousseau (voir [Identifiants et secrets](credentials.md))
- Sous **Linux**, le paquet fournissant `secret-tool` pour utiliser le trousseau natif Secret Service (`sudo apt install libsecret-tools` sous Debian/Ubuntu, `libsecret` sous Fedora/Arch) ; à défaut ou hors session graphique/D-Bus, `--fallback` permet le stockage explicite en fichier local (voir [Identifiants et secrets](credentials.md)).
- OpenCode CLI sur le poste (`npm uninstall -g opencode-ai && npm install -g @opencode/cli@2.4.1`) **uniquement en isolation partielle** : en isolation complète (le défaut), codebox installe OpenCode dans la sandbox et ne le vérifie pas sur le poste.
- L'un des runtimes disponibles :
  - [Microsandbox](https://github.com/superradcompany/microsandbox) sur un Mac Apple Silicon, Linux (KVM) ou Windows arm64/x64 (Windows Hypervisor Platform / WHP) — **rien à installer** : codebox télécharge et vérifie l'exécutable `msb` automatiquement au premier démarrage ;
  - [agent-vm](https://github.com/sylvinus/agent-vm) ([Lima](https://lima-vm.io) requis) sur macOS ou Linux : une VM Debian persistante par workspace, clonée depuis un template de base construit par codebox.

Le mode manuel (`MSB_PATH`) et les prérequis plateforme de Microsandbox sont détaillés dans [Runtime Microsandbox](runtime-microsandbox.md).

## NixOS : activer nix-ld avant l'installation

Les binaires Linux publiés (codebox, la bibliothèque FFI du SDK Microsandbox et le runtime `msb` téléchargé au premier démarrage) sont liés dynamiquement à la glibc. NixOS ne fournit pas le chargeur dynamique aux emplacements standard (`/lib64/...`) : sans préparation, l'exécution échoue avec le message « NixOS cannot run dynamically linked executables intended for generic linux environments out of the box » ([explication](https://nix.dev/permalink/stub-ld)).

La solution est [nix-ld](https://github.com/nix-community/nix-ld), un module NixOS prévu pour exécuter ce type de binaires. Il fournit le chargeur et un jeu de bibliothèques par défaut qui couvre toute la chaîne codebox + Microsandbox (glibc, libgcc) : une seule activation suffit, aucune bibliothèque supplémentaire n'est à déclarer.

1. Ajouter à votre configuration (le plus souvent `/etc/nixos/configuration.nix`) :

   ```nix
   programs.nix-ld.enable = true;
   ```

2. Appliquer la configuration : `sudo nixos-rebuild switch`.
3. Se déconnecter puis se reconnecter à la session (une seule fois, pour propager les variables d'environnement de nix-ld).
4. Lancer l'installateur (ou relancer `~/.local/bin/codebox setup` si codebox est déjà installé).

L'installateur détecte NixOS (`/etc/NIXOS`) et s'arrête avant tout téléchargement si le chargeur nix-ld est absent, en rappelant ces étapes. Si une erreur « cannot open shared object file » apparaît malgré tout, la bibliothèque manquante peut être ajoutée via `programs.nix-ld.libraries`.

Alternative sans modifier la configuration système (dépannage, plus lourd) : `nix-shell -p steam-run --run "steam-run ~/.local/bin/codebox"`.

## Depuis les sources (contributeurs)

Prérequis : [Go](https://go.dev) >= 1.22 et une chaîne C native (Xcode Command Line Tools sur macOS, `gcc` sur Linux, MinGW-w64 x64 ou LLVM-MinGW sur Windows ; sous Windows arm64, la chaîne doit cibler `aarch64-w64-mingw32`).

```bash
go -C apps/codebox build -o ../../codebox ./cmd/codebox
go -C apps/codebox test ./...
```
