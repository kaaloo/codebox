```
               _      _
  ___ ___   __| | ___| |__   _____  __
 / __/ _ \ / _` |/ _ \ '_ \ / _ \ \/ /
| (_| (_) | (_| |  __/ |_) | (_) >  <
 \___\___/ \__,_|\___|_.__/ \___/_/\_\
```

[![CI](https://github.com/etalab-ia/codebox/actions/workflows/ci.yml/badge.svg)](https://github.com/etalab-ia/codebox/actions/workflows/ci.yml)
[![version](https://img.shields.io/github/v/release/etalab-ia/codebox?label=version&sort=semver)](https://github.com/etalab-ia/codebox/releases/latest)
[![go](https://img.shields.io/github/go-mod/go-version/etalab-ia/codebox?filename=apps%2Fcodebox%2Fgo.mod&label=go)](https://go.dev/dl/)
[![licence](https://img.shields.io/github/license/etalab-ia/codebox?label=licence)](LICENSE)
![statut](https://img.shields.io/badge/statut-exp%C3%A9rimental-orange)
![plateformes](https://img.shields.io/badge/plateformes-darwin%20%7C%20linux%20%7C%20windows-blue)

⚠️ **PROJET EXPÉRIMENTAL : bac à sable de R&D pour évaluer l'exécution isolée d'agents de code. Rien de stable, tout peut changer.** ⚠️

# codebox

**Un environnement OpenCode isolé dans une microVM Microsandbox, piloté par le TUI dans la sandbox par défaut ou par le TUI du poste en mode backend explicite.**

Par défaut, l'agent et son TUI tournent dans la microVM Microsandbox avec une plateforme d'inférence compatible OpenAI (ou Mistral AI, ou un serveur local). Le mode backend et agent-vm restent des choix explicites.

```text
full (défaut) : terminal du poste ──> TUI OpenCode dans la sandbox
                                      /workspace = volume de la sandbox, fichiers transférés par filtre
                                      aucun port serveur OpenCode du poste (4096)

backend (explicite) : TUI du poste ──> 127.0.0.1:4096 ──> opencode serve dans la sandbox
                                       previews de la sandbox : à la demande (`codebox ports add`)
```

Ce n'est **pas un produit** : c'est un terrain de jeu pour mesurer l'UX (latence, reconnexion, persistance de session, previews web) et comparer les frontières d'isolation.

## Installation

Place-toi d'abord dans le dossier de ton projet (`cd mon-projet`) : l'installateur lance directement l'assistant de premier démarrage dans le répertoire courant.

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

L'installateur choisit une seule release stable, télécharge le binaire et `SHA256SUMS` depuis cette même release, puis compare le hash avant de remplacer l'installation. Il annonce le résultat, traite `PATH` (en demandant l'autorisation avant de modifier un fichier de shell) puis lance l'assistant `codebox` dans le dossier courant.

Prérequis : au moins une **plateforme d'inférence** — plateforme compatible OpenAI par défaut (OpenAI, Scaleway, OpenRouter ou tout endpoint `/v1`), Mistral AI, ou un serveur local (Ollama, LM Studio, llama.cpp, sans clé API, avec Microsandbox). Le runtime Microsandbox est téléchargé et vérifié automatiquement au premier démarrage. En isolation complète (le défaut), OpenCode est installé dans la sandbox : aucune installation sur le poste n'est nécessaire. En isolation partielle, le poste doit fournir l'OpenCode CLI (`npm uninstall -g opencode-ai && npm install -g @opencode/cli@2.4.1`).

Binaires par plateforme, installation manuelle, vérification, compilation depuis les sources : [docs/installation.md](docs/installation.md).

## Démarrage rapide

Dans le dossier d'un projet, lance simplement :

```bash
codebox
```

Au premier lancement, un assistant court (accueil, provider et clé, agent, sandbox, skills, MCP) configure le poste et le projet en une seule passe, puis démarre la microVM **Microsandbox en isolation `full`** : l'agent, sa TUI et ses identifiants tournent dans la microVM, dont le workspace est isolé (aucun fichier du poste n'y est monté). Le runtime Microsandbox est téléchargé et vérifié automatiquement au démarrage.

| Commande | Rôle |
|---|---|
| `codebox` | Premier lancement combiné puis démarrage du projet |
| `codebox setup` | Connexions du poste, clés enregistrées et valeurs par défaut globales |
| `codebox init` | Configuration ou reconfiguration d'un projet |
| `codebox init --advanced` | Modèle, serveur local, ressources (CPU/mémoire), isolation et stockage des skills |

### Plateforme et clé

Choisis une plateforme **compatible OpenAI** (OpenAI, Scaleway, OpenRouter ou tout endpoint `/v1`), **Mistral AI**, ou un **serveur local** (Ollama, LM Studio, llama.cpp — détecté automatiquement sur `localhost`, sans clé API, avec Microsandbox). Les modèles de chaque plateforme choisie sont proposés dès l'étape 2 puis accessibles via `/models` dans OpenCode et `/model` dans Pi. La plateforme est choisie par projet, tandis que les clés API sont stockées dans le trousseau du poste et liées à leur plateforme et leur hôte — jamais écrites dans le repo. Pour gérer les clés globales : `codebox setup` ou [docs/credentials.md](docs/credentials.md).

### Agent

**OpenCode** (recommandé) est l'agent principal, avec ses greffons et MCP. **Pi** est un agent terminal plus léger compatible avec les MCP distants.

### Sandbox

**Microsandbox** (recommandé) travaille sur une copie filtrée du projet (`.env`, fichiers ignorés et secrets exclus par défaut). **agent-vm** (macOS/Linux, expérimental) partage directement le dossier du projet avec la VM. Détails : [docs/plateformes.md](docs/plateformes.md).

### Skills

Les skills apportent à l'agent des référentiels de l'État (sécurité ANSSI, RGAA, DSFR…). Aucune n'est cochée par défaut ; le mode de stockage se règle via `codebox init --advanced`.

### MCP

Les serveurs MCP connectent l'agent à des services ou outils (`data.gouv.fr`, `chrome-devtools`…). Aucun n'est coché par défaut.

Pour aller plus loin (prompts d'exemple, variables d'environnement, configuration complète) : [docs/quickstart.md](docs/quickstart.md) et [docs/config.md](docs/config.md).

## Documentation

| Page | Contenu |
|---|---|
| [Installation](docs/installation.md) | Binaires, installateurs, vérification, dépendances du poste, compilation depuis les sources |
| [Démarrage rapide](docs/quickstart.md) | Premier lancement et prompts d'exemple complets |
| [Configuration](docs/config.md) | Assistant `setup`, variables d'environnement, fichiers gérés, redirections de ports par projet, skills, MCP, modèle OpenCode |
| [Identifiants et secrets](docs/credentials.md) | Trousseau, résolution des clés API, protection par runtime, GitHub dans la sandbox |
| [Statistiques d'usage](docs/stats.md) | Consentement, commandes `stats`, données partagées et jamais collectées, envoi non bloquant |
| [Sécurité du workspace](docs/workspace-security.md) | Workspace isolé, filtre de transfert, export des changements |
| [Utilisation](docs/usage.md) | Commandes, instances par projet, niveaux d'isolation, répertoire de travail |
| [VS Code et ACP](docs/vscode.md) | Configuration du client VS Code, sécurité, export des changements et qualification native |
| [Runtime Microsandbox](docs/runtime-microsandbox.md) | Téléchargement vérifié, mode manuel (`MSB_PATH`), prérequis plateforme |
| [Plateformes](docs/plateformes.md) | Plateformes prises en charge, trousseaux natifs, et ce qui est réellement qualifié |
| [Runtime agent-vm](docs/runtime-agent-vm.md) | VM Lima persistante, template de base |
| [Dépannage](docs/troubleshooting.md) | Backend jamais healthy et diagnostic Microsandbox |
| [Choix de conception](docs/design.md) | Décisions structurantes et documents de décision |
| [Développement](docs/development.md) | Architecture interne, hooks pre-commit, CI et publication |
| [Playbook d'ingénierie](docs/engineering-playbook.md) | Qualité, tests, sécurité, revues et PR empilées |
| [Qualification bêta](docs/qualification-beta.md) | Protocole de test manuel de la version bêta |

## Contribuer

Le [guide de contribution](CONTRIBUTING.md) décrit les tickets, branches, validations, commits, revues et pull requests. Le [playbook d'ingénierie](docs/engineering-playbook.md) détaille les pratiques de qualité, de test et de sécurité, y compris les PR empilées avec `gh stack`. Les instructions communes aux agents de codage sont dans [AGENTS.md](AGENTS.md).

L'architecture du portage Go, les hooks pre-commit (gitleaks) et le pipeline d'intégration continue et de publication (release-please) sont documentés dans [docs/development.md](docs/development.md). La résolution typée de la configuration (sources, précédence, schémas des fichiers gérés, transition depuis `.env`) est documentée dans [docs/config.md](docs/config.md).

---

codebox · département IA dans l'État (IAE), DINUM · Licence MIT
