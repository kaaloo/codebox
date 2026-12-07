# Utilisation

## Commandes

```bash
codebox                                         # démarre (CODEBOX_RUNTIME) et attache le TUI
codebox --runtime microsandbox                  # démarre Microsandbox et attache le TUI
codebox --runtime agent-vm                      # démarre agent-vm et attache le TUI
codebox --agent pi                              # sélectionne l'agent Pi pour ce lancement
codebox start --runtime microsandbox            # démarre un backend sans attacher le TUI
codebox stop                                    # arrête l'instance du projet courant
codebox stop --all                              # arrête toutes les instances codebox
codebox check                                   # santé du backend actif + plateforme d'inférence + ports forwardés (Microsandbox)
codebox logs --runtime microsandbox             # affiche les journaux puis quitte
codebox logs --follow --runtime microsandbox    # suit les journaux jusqu'à interruption
codebox shell --runtime microsandbox            # shell dans un runtime explicite
codebox restart --runtime microsandbox          # arrête puis relance l'instance existante
codebox recreate --runtime microsandbox         # recrée le sandbox (destructif, demande confirmation)
codebox clean --runtime microsandbox            # supprime le sandbox et son état local
codebox doctor --runtime microsandbox           # vérifie l'installation du runtime
codebox plugins [--json]                        # affiche les plugins compilés, capacités et défauts
codebox stats show                              # état des statistiques d'usage optionnelles (on, off, show)
codebox version                                 # identifie le binaire (version, commit, plateforme)
codebox help                                    # liste les commandes
```

Les commandes avancées (`codebox secrets`, `codebox models`) ne figurent plus dans l'aide par défaut afin de garder le parcours principal lisible, mais restent pleinement fonctionnelles en invocation directe (voir [Configuration](config.md) et [Identifiants et secrets](credentials.md)). Les options `--runtime <id>`, `--agent <id>` et `--credential-store <id>` acceptent tout identifiant listé par `codebox plugins`.

Lancer `codebox` sans commande utilise Microsandbox/full par défaut et lance le TUI OpenCode dans la sandbox. S'il existe déjà une session dans le projet, le TUI la reprend automatiquement (`opencode --continue`) ; au premier lancement, il s'ouvre normalement. `/new` démarre une nouvelle conversation. Si codebox ne peut pas vérifier l'existence de la session ou si le CLI OpenCode installé n'annonce pas `--continue`, il avertit et ouvre le TUI sans reprise plutôt que d'échouer. En mode backend explicite, le serveur de la sandbox écoute sur 4096 et le TUI du poste s'y attache ; ce port n'est pas transféré en mode full. Les previews Microsandbox sont publiées à la demande sur `127.0.0.1` avec `codebox ports add <port>` (aucun port n'est publié par défaut afin de laisser plusieurs projets tourner en parallèle ; voir [Configuration](config.md)). Les commandes et les flags de plugin peuvent être donnés dans n'importe quel ordre (`codebox --runtime microsandbox start` et `codebox start --runtime microsandbox` sont équivalents). Les anciens drapeaux `--microsandbox`, `--agent-vm` et `--harness` ont été supprimés et renvoient une erreur explicite. La commande `code` n'existe pas : la taper renvoie une erreur explicite.

Les environnements sont identifiés par projet (répertoire racine du worktree Git) : chaque projet a sa propre instance `cb-<nom>-<suffixe>`, et les commandes `stop`, `logs`, `shell`, `clean` et `check` ciblent le projet courant. `codebox stop` n'arrête que l'instance du projet courant ; `codebox stop --all` arrête toutes les instances codebox, tous runtimes confondus.

Les runtimes ne doivent pas tourner simultanément si leurs ports de preview entrent en conflit. Le port serveur 4096 n'est transféré qu'en mode backend. Si un autre runtime est déjà actif, `codebox` (attachement), `codebox start` et `codebox restart` proposent de l'arrêter avant de continuer. Quand tu quittes le TUI OpenCode, l'attachement propose aussi d'arrêter le backend ; répondre non le laisse disponible pour une reconnexion. `codebox restart` arrête puis relance la même instance sans la recréer ; `codebox recreate` détruit et reconstruit l'environnement, perdant les sessions, les outils installés et les fichiers propres à la sandbox. La recréation demande une confirmation interactive (refusée hors TTY, pour CI et scripts).

## Premier lancement Microsandbox

Dans un terminal interactif, le lancement affiche les étapes terminées : copie du projet, skills, MCP et disponibilité de l'agent. La copie indique les fichiers `.env` et les fichiers sensibles exclus. Les avertissements sont regroupés sur une seule ligne.

Si le projet contient des plugins ou des commandes MCP non approuvés, un menu propose **Approuver et démarrer**, **Voir le détail** ou **Quitter**. L'approbation reste sur le poste et porte sur le contenu présenté. Un fichier modifié exige une nouvelle approbation. Cela inclut le contenu des plugins locaux déclarés, y compris avec une URL `file://` : leurs chemins doivent rester dans le projet et ne pas utiliser de liens symboliques. Sans terminal interactif, le lancement reste bloqué : relire les entrées avec `codebox trust status`, puis les approuver explicitement avec `codebox trust approve`.

La durée complète d'un démarrage réussi, y compris la mise à jour de la configuration de l'instance, est enregistrée dans le répertoire d'état local (`launch-timings.json`). En mode backend, la mesure inclut l'attente de disponibilité de l'agent ; une attente qui échoue n'enregistre aucune durée. Le premier démarrage avec installation des outils et les démarrages suivants ont des mesures séparées. Sans mesure préalable, aucune durée chiffrée n'est annoncée. La première durée avec installation reste conservée, même après de nouveaux démarrages.

La version gérée est **OpenCode v2.4.1**, distribuée par `@opencode/cli` (et non par l'ancien paquet `opencode-ai`). En mode `full`, les sondes de session et le TUI utilisent `--standalone` : aucun service OpenCode autonome ne doit survivre au propriétaire du terminal. En mode `backend`, `opencode --server <url>` remplace `opencode attach`, avec un mot de passe transmis uniquement dans l'environnement (`OPENCODE_PASSWORD`) et l'identité fixe `opencode`. La santé utilise `/api/info` et les sessions l'API v2 paginée, limitée au projet de la sandbox.

**Migration depuis v1.** Sur le poste, désinstaller `opencode-ai` avant d'installer `@opencode/cli@2.4.1` évite la collision npm sur le binaire `opencode`. Les VM agent-vm gérées sont mises à jour en place au lancement, sans supprimer leurs sessions ; un template agent-vm personnalisé doit fournir v2.4.1 lui-même. Les anciens sandboxes Microsandbox ont un script d'entrée immuable : codebox refuse de les réutiliser et demande `codebox recreate --runtime microsandbox`. Exporter d'abord les sessions et les changements utiles : cette recréation est destructive et n'est jamais automatique. La reprise automatique concerne les sessions du magasin v2 ; codebox n'effectue pas de conversion des anciennes bases v1. Conserver des exports réalisés avec l'ancien CLI si leur historique doit être importé dans v2 (`opencode session import <fichier>`). `codebox shell` et `codebox stop` restent utilisables sur un ancien sandbox pour récupérer les données avant toute recréation. Les projets peuvent conserver leur JSONC v1 : OpenCode traduit les champs historiques ; codebox émet des providers et permissions natifs v2 et contrôle aussi les déclarations `plugins` et `mcp.servers` dans sa revue de confiance.

OpenCode conserve la version installée dans la sandbox : la vérification de mise à jour est désactivée au lancement, quel que soit le runtime (Microsandbox, agent-vm), par la variable d'environnement `OPENCODE_DISABLE_AUTOUPDATE=1`. Le service de mise à jour v2 lit cette variable de processus ; codebox ne s'appuie pas sur un champ de configuration historique `autoupdate` et ne réécrit pas les fichiers globaux de l'utilisateur. `opencode upgrade` reste disponible pour une mise à jour volontaire.

## Niveaux d'isolation

`--isolation backend|full` (ou la variable d'environnement `CODEBOX_ISOLATION`) choisit où vit l'agent :

```bash
codebox --runtime microsandbox --isolation full    # tout l'agent tourne dans la microVM
codebox --runtime agent-vm --isolation backend     # serveur dans la VM, TUI sur le poste
```

En mode `full` (défaut sur un poste/projet non configuré), le TUI lui-même tourne dans la sandbox et le poste n'est qu'un passe-plat terminal ; `codebox check` rapporte alors l'état de la VM au lieu de sonder un endpoint de santé, qui n'existe pas dans ce mode. Le mode `backend` est un choix explicite : `opencode serve` tourne dans la sandbox et le TUI s'y attache depuis le poste ; seul le processus serveur est confiné, le TUI et les identifiants de connexion restent côté poste. Sur le runtime Microsandbox, `check` sonde aussi chaque port explicitement configuré par le projet depuis le poste : toute réponse HTTP est une preview joignable, aucune réponse suggère le correctif côté sandbox (bind `0.0.0.0`). Les autres runtimes n'ont pas de forward de port du poste et ne sont pas sondés.

```bash
codebox check --isolation full             # état de la VM, pas de health check
```


## Répertoire de travail

Sans `WORKSPACE_DIR` explicite, la racine du projet courant est utilisée : Microsandbox en transfère une copie filtrée vers la sandbox ; agent-vm la monte sur `/workspace`. Pour choisir une autre source/racine :

```bash
export WORKSPACE_DIR="$HOME/Code/mon-projet"
codebox
```

## Barre d'état (OpenCode et Pi)

En isolation `full` (mode par défaut), codebox installe automatiquement une barre d'état dans le répertoire global de l'agent dans la sandbox (`~/.config/opencode/plugins/codebox-status/` pour OpenCode, `~/.pi/agent/extensions/codebox-status/` pour Pi), en dehors du repo du projet : aucune question supplémentaire n'est posée pendant `codebox init` et l'écran de confiance projet ne s'applique pas.

Deux lignes s'affichent sous la zone de saisie, quelle que soit la plateforme d'inférence (compatible OpenAI, Mistral AI ou serveur local) :

```text
OpenAI Compatible · gpt-oss-120b · medium │ mon-projet (main)
Contexte ███░░░░░░░ 31% │ Session 481k tok
```

- **Ligne 1** : plateforme, modèle actif, niveau de réflexion (masqué s'il n'y en a pas), dossier du projet et branche Git. Elle se met à jour lors d'un changement via `/model`.
- **Ligne 2** : part de la fenêtre de contexte utilisée (la jauge passe à l'orange à 70 % et au rouge à 90 %) et nombre de tokens estimé de la session.

**Limite connue :** lorsqu'une plateforme ne renvoie pas le décompte exact, les tokens locaux sont estimés à environ 4 caractères par token.
