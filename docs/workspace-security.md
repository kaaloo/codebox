# Sécurité du workspace

**En mode Microsandbox, le checkout du poste n'est pas monté dans la sandbox.** La sandbox possède son propre workspace, un volume interne à la sandbox : aucun fichier du poste — `.env`, secret non commité, fichier ignoré — n'est lisible depuis l'agent. Le contenu ne traverse la frontière que par un **transfert filtré**, jamais par un montage.

## Transfert poste → sandbox (filtre refus par défaut)

Chaque synchronisation — provisioning initial et chaque rafraîchissement — résout un ensemble de fichiers concret, visible avant qu'un octet ne traverse. Sont **exclus par défaut** :

- les fichiers `.env` / `.env.*` (hors `.env.example` / `.env.sample`) ;
- les fichiers signalés par le détecteur de secrets que codebox fournit lui-même : [gitleaks](https://github.com/gitleaks/gitleaks) version 8.30.1, téléchargé à la première utilisation depuis la publication officielle. Deux hashes SHA-256 figés dans le binaire sont vérifiés : celui de l'archive avant toute extraction, puis celui de l'exécutable après extraction et à chaque réutilisation ; le cache n'est jamais un lien symbolique et vit dans un répertoire d'état absolu. Rien n'est à installer sur le poste. Si le binaire ne peut pas être préparé (première utilisation hors ligne, par exemple), l'avertissement indique que la détection n'a pas tourné ; le filtre par nom, lui, s'applique toujours ;
- les fichiers ignorés par Git (c'est là que vivent les `.env` locaux et l'état dérivé) ;
- les symlinks (un lien peut résoudre hors de l'ensemble résolu) ;
- la métadonnée `.git` (le repo de la sandbox est créé **dans** la sandbox).

Le filtre est **structurellement inévitable** : le transfert écrit un payload unique construit depuis l'ensemble résolu, pas une copie d'arborescence. Un fichier refusé ne peut donc pas se retrouver dans la sandbox.

```
codebox workspace status          # ce qui traverserait, ce qui est refusé et pourquoi
codebox workspace allow <chemin>  # réintégrer explicitement un fichier précis
codebox workspace deny <chemin>   # revenir au refus par défaut
codebox workspace sync [--force]  # rafraîchir le workspace de la sandbox
```

Il n'y a **pas** d'option « tout inclure » : une réintégration est une décision par fichier, enregistrée dans l'état du poste.

## Retour des changements

Les modifications faites dans la sandbox ne reviennent jamais en écriture directe dans ton checkout :

```
codebox workspace export [--out <fichier>]
```

produit un patch (fichiers suivis et nouveaux) écrit dans l'état du poste, à relire puis appliquer avec `git apply`. Avec le grant GitHub activé, la sandbox peut aussi livrer ses changements par branche/PR après revue ; aucun push n'est automatique.

**Non destructif :** `workspace sync` refuse de rafraîchir si la sandbox contient du travail non commité ; il nomme les fichiers et n'écrase qu'avec `--force`.

## Instances héritées et scan d'hygiène

Une instance créée avant ce modèle porte un **montage lié** du poste : sa sandbox peut lire ton checkout. Elle n'est jamais convertie sur place — `codebox` refuse de la démarrer et indique la recréation explicite (`codebox clean --runtime microsandbox` puis `start`).

Le scan de démarrage n'est plus une frontière de sécurité : il reste un **conseil d'hygiène** qui signale les fichiers ressemblant à des secrets dans le checkout. Sa détection est réutilisée à la frontière de transfert, où le refus est effectif.

**agent-vm monte toujours le workspace** : l'isolation par transfert filtré ne s'y applique pas, et le scan y garde son rôle bloquant. Pour un projet qui doit exposer le checkout à la sandbox, ce runtime reste le choix explicite.

Sur Microsandbox, aucun port de preview n'est publié par défaut : ajoutez les ports voulus à la demande avec `codebox ports add <port>` pour joindre les serveurs de dev depuis le navigateur du poste (`http://localhost:3000`, etc.).

## Filtrage réseau sortant (Microsandbox)

Conformément aux recommandations ANSSI (`ANSSI-PA-119 R35` et `ANSSI-PA-114 §3.9.10`), la sandbox Microsandbox applique par défaut une politique de **refus par défaut en sortie (`--network strict`)** :

- **`strict` (défaut)** : seuls le DNS de la passerelle, les endpoints des plateformes d'inférence configurées (plateforme compatible OpenAI, Mistral AI, ou serveur local sur son port dédié), les hôtes des liaisons explicitement approuvées (`github`, secrets de projet) et les MCP distants activés sont autorisés. Les outils OpenCode `webfetch` et `websearch` sont désactivés par défaut.
- **`registries` (temporaire)** : `codebox --network registries` élargit temporairement la liste blanche aux principaux registres de paquets (`Go`, `npm`, `PyPI`, `Crates`, `Alpine`, `Debian`, `Node.js`, `GitHub releases`) pour installer des dépendances tout en laissant Internet général et `webfetch`/`websearch` bloqués.
- **`open` (temporaire)** : `codebox --network open` autorise temporairement l'accès Internet public et active `webfetch`/`websearch` (par exemple pour une recherche web approfondie), tout en maintenant le blocage des réseaux privés (`RFC 1918`), loopback, link-local et métadonnées cloud (`169.254.169.254`).

Le flag `--network` (ou `CODEBOX_NETWORK`) n'est pas enregistré dans `.codebox/project.json` : un lancement standard revient toujours en mode `strict`. La politique réseau étant figée à la création de la sandbox Microsandbox, un changement de mode ou de destinations autorisées signale la nécessité d'un `codebox recreate`. Pour les sandboxes créées avant ce changement, lancez `codebox recreate` une fois afin d'appliquer le filtrage `strict` par défaut.
