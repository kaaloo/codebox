# Qualification bêta

Ce protocole complète les workflows GitHub Actions. Les runners hébergés
qualifient les compilations natives, les tests unitaires, les installateurs,
le contrat OpenCode hôte et les fixtures. Le workflow dédié `msb-kvm-smoke.yml`
exécute également `TestMSBHardwareQualification` sur `/dev/kvm` imbriqué
(`ubuntu-24.04` `x86_64`) pour prouver le démarrage `libkrun`, l'exclusion `.env`
de l'espace scellé, l'attachement PTY `AttachInteractive` et la persistance après
redémarrage sous Linux `x86_64` uniquement ; il ne remplace pas la qualification
native sur macOS Apple Silicon (`Hypervisor.framework`/`kqueue`), Linux `arm64`
ou Windows WHP.

## Prérequis

- Utiliser un checkout de la révision candidate, avec son tag/version noté.
- Utiliser une machine physique ou un hôte de virtualisation dédié, pas une
  VM imbriquée non qualifiée.
- Installer OpenCode conformément au README. Microsandbox n'a pas besoin d'être
  installé : `codebox start --runtime microsandbox` télécharge et vérifie le runtime
  géré si nécessaire ; `codebox doctor --runtime microsandbox` est en lecture seule
  et ne l'installe pas.
- Pour un test réel de transport vers une plateforme d'inférence, utiliser une clé de test révocable.
  Ne jamais mettre une clé dans le rapport ou les artefacts de CI.
- Prévoir un checkout jetable contenant un dépôt Git synthétique pour les
  parcours qui créent ou modifient un projet.

## Parcours sur chaque hôte

1. Noter OS, architecture, matériel ou hyperviseur natif, version du CLI,
   version du runtime et date. Lancer `codebox version`.
2. Vérifier le diagnostic sans effet de bord : définir `$MSB_HOME` vers un
   répertoire temporaire vide et retirer `MSB_PATH` et
   `MSB_LIBKRUNFW_PATH`, puis lancer
   `codebox doctor --runtime microsandbox`. La commande doit échouer en indiquant
   que le runtime manque, sans créer de fichier. Répéter après installation
   et confirmer que le runtime est diagnostiqué. Lancer aussi
   `codebox setup doctor` et `codebox setup doctor --json`; les deux
   rapports doivent être cohérents et ne contenir aucune valeur secrète.
   Conserver localement le JSON comme pièce d'évidence; le relire et le
   redacter avant de le joindre à un ticket ou à un compte rendu.
3. Les workflows GitHub Actions fournissent les preuves de build et des tests
   unitaires par architecture. Ne lancer `go -C apps/codebox test ./...` que depuis un
   checkout contributeur avec Go et les outils C requis; son absence sur un
   poste d'atelier ne bloque pas le test du binaire installé.
4. Avec un projet Git jetable, tester le parcours utilisateur vide : lancer
   `codebox`, répondre au parcours combiné, puis vérifier le démarrage en
   isolation `full`. Exécuter ensuite `codebox check --isolation full`. Vérifier
   que le TUI tourne dans l'invité et que `/workspace` est invité, pas un montage
   du checkout hôte.
5. Créer un fichier-canari non secret dans le checkout hôte et un fichier
   `.env` factice contenant `OPENAI_COMPATIBLE_API_KEY=host-canary-not-a-secret`. Après
   synchronisation ou actualisation, vérifier depuis l'invité que le canari
   filtré n'est pas lisible. Ne pas utiliser une vraie valeur de secret.
6. Modifier un fichier dans l'invité, lancer `codebox workspace export` pour
   produire un diff, revoir ce diff, puis appliquer uniquement les changements
   retenus. Confirmer qu'aucune écriture directe n'a touché le checkout avant
   l'application explicite.
7. Tester `codebox stop`, le redémarrage non destructif et la reconnexion.
   Confirmer que l'état annoncé comme persistant l'est, sans recréation
   implicite.
8. Répéter dans un projet existant avec des fichiers de configuration et du
   texte utilisateur préexistants : lancer `codebox init --replace` et vérifier
   que les réglages inconnus/non gérés et le texte utilisateur hors section gérée
   d'`AGENTS.md` restent intacts.
9. Cloner un dépôt d'équipe jetable qui contient une configuration
   codebox versionnée. Vérifier `codebox check`, un `codebox update`
   sans changement attendu, puis le démarrage et l'export de changements dans
   une branche de test. Ne pas utiliser un dépôt contenant des secrets ou du
   contenu de production.
10. Sur macOS arm64 uniquement, exécuter les parcours réseau de
    `apps/codebox/tests/integration/credentials/README.md` dans le laboratoire dédié et avec
    une clé de test révocable. Distinguer un échec de préparation du laboratoire
    d'un échec d'assertion. Le laboratoire documenté dépend des interfaces et
    commandes macOS : ne pas présenter ce résultat comme preuve de transport
    sur Linux ou Windows.

## Parcours combiné du premier lancement (#461)

Ces parcours complètent le cycle général avec des captures des écrans réels. Le
checkout, le `HOME` et les deux projets sont jetables ; aucune capture ne contient
de clé, de jeton ou de chemin privé.

1. **Poste et projet neufs.** Lancer `codebox` dans le premier projet. Capturer
   les six écrans : accueil, plateforme/clé, agent, machine, skills et MCP.
   Vérifier l'absence de sélection de modèle, de question sur le stockage des
   skills et d'écran de revue. Valider des sélections skills/MCP vides. Le
   manifeste est écrit avant le téléchargement du runtime, qui ne commence qu'au
   lancement effectif de l'agent.
2. **Second projet sur le même poste.** Dans un second projet, choisir une
   plateforme déjà enregistrée : la clé n'est pas redemandée. Vérifier que le
   manifeste contient la plateforme du projet et que les autres connexions du
   poste sont conservées. Si possible, choisir une plateforme différente de celle
   du premier projet pour démontrer leur indépendance.
3. **Reprise après interruption.** Interrompre après la plateforme mais avant
   l'application du projet, puis relancer. La clé enregistrée n'est pas
   redemandée et le journal permet de terminer ; après succès, il est supprimé.
4. **Reconfiguration et réglages avancés.** Sur un projet existant, vérifier que
   les choix et les approbations sont préservés. Ouvrir `codebox init --advanced`
   pour modifier le stockage des skills, le modèle, l'isolation ou les ressources,
   qui restent absents du parcours par défaut.
5. **Script.** Sans terminal, `codebox init --root <projet>` sans `--yes` refuse
   d'écrire et ne lit pas de réponses sur stdin. La commande équivalente avec
   `--provider`, les autres options nécessaires et `--yes` applique la
   configuration sans invite.

## Protocoles par plateforme

Exécuter les étapes communes 1 à 10 sur chaque hôte, puis les contrôles
spécifiques ci-dessous. Une cible sans runtime disponible ou avec un
prérequis d'hyperviseur absent est « non qualifiée », pas un échec de
codebox : noter l'écart dans la matrice.

### macOS arm64

Prérequis : Apple Silicon, Hypervisor.framework, OpenCode, codebox.

1. Microsandbox : installer par `codebox start --runtime microsandbox`, vérifier
   `codebox doctor --runtime microsandbox`, lancer le parcours en isolation `full`,
   puis `codebox stop`.
2. Contraintes `MSB_HOME` sur macOS (`msb` 0.8.4+) : utiliser un chemin canonique
   (`pwd -P`, par ex. `/private/tmp/...` plutôt que le lien symbolique `/tmp/...`,
   qui provoque `mount workspace_...: Not a directory (os error 20)`) et suffisamment
   court pour respecter la limite de 104 octets des sockets Unix.
3. Noter si l'hôte est une machine de l'utilisateur, une machine CI dédiée,
   ou un Mac distant géré, car la confiance n'est pas équivalente.
4. Sur poste Apple Silicon (M3+ / macOS 15+), le script isolé
   `bash apps/codebox/tests/integration/qualification/qualify-dual-pass.sh` automatise
   les passes `darwin-arm64` (natif) et `linux-arm64` (via `msb --nested-virt=true`)
   avec rédaction et nettoyage automatiques (`--dry-run` pour valider la configuration).

### Linux amd64

Prérequis : `/dev/kvm` ouvert par l'utilisateur, OpenCode, codebox.

1. Vérifier `test -r /dev/kvm -a -w /dev/kvm` ; le résultat et la commande
   doivent apparaître dans le rapport.
2. Microsandbox : installer par `codebox start --runtime microsandbox`, vérifier
   `codebox doctor --runtime microsandbox`, lancer le parcours en isolation `full`,
   puis `codebox stop`.
3. Si l'hôte est une VM cloud, ne qualifier Microsandbox que lorsque KVM est
   réellement disponible dans l'invité ; sinon la preuve est invalide.

### Linux arm64

Prérequis et parcours identiques à Linux amd64, mais l'architecture native
doit être confirmée (`uname -m` = `aarch64`). Ne pas accepter un test amd64
émulation comme preuve arm64.

Option de qualification locale depuis un Mac Apple Silicon (M3+ / macOS 15+) :
lancer un bac à sable externe jetable avec `msb create --nested-virt=true --cpus 4 --memory 8G --root-disk 16G --net public golang:1.26-bookworm`, vérifier dans l'invité
`uname -m` = `aarch64` et `test -r /dev/kvm -a -w /dev/kvm` (code 0), compiler
`codebox` nativement (`CGO_ENABLED=1`) et exécuter le protocole contre des
microVM imbriquées sur `/dev/kvm`. Consigner explicitement ce contexte hôte dans
le rapport ; si `--nested-virt` ou `/dev/kvm` échoue, marquer la passe **non
qualifiée (bloquée par l'hôte)** sans repli sur l'émulation.

### Windows amd64

Prérequis : Windows 10 ou 11 x64, Windows Hypervisor Platform activée,
OpenCode, codebox.

1. Vérifier la fonctionnalité WHP dans les fonctionnalités Windows, puis
   redémarrer si elle vient d'être activée.
2. Exécuter le protocole commun dans PowerShell, y compris le parcours
   d'installation avec `install.ps1`.
3. Microsandbox : installer par `codebox start --runtime microsandbox`, vérifier
   `codebox doctor --runtime microsandbox`, lancer le parcours en isolation `full`,
   puis `codebox stop`.
4. Ne pas remplacer WHP par WSL2 ou Hyper-V embarqué sans preuve : le backend
   annoncé est WHP.

### Windows arm64

Prérequis : Windows 10 ou 11 arm64, WHP, OpenCode, codebox.

1. Confirmer l'architecture native (`$env:PROCESSOR_ARCHITECTURE` = `ARM64`).
2. Exécuter le protocole commun dans PowerShell, y compris `install.ps1`.
3. Microsandbox : installer par `codebox start --runtime microsandbox`, vérifier
   `codebox doctor --runtime microsandbox`, lancer le parcours en isolation `full`,
   puis `codebox stop`.

## Matrice de preuve

Compléter une ligne par combinaison réellement testée. « Non testé » et
« bloqué par l'hôte » ne valent pas « réussi ».

| OS / architecture | Hôte / contexte | Runtime / backend natif | Version CLI / runtime | `setup doctor` | Doctor runtime | Parcours | Résultat / lien vers preuve |
|---|---|---|---|---|---|---|---|
| macOS arm64 | | Microsandbox / Apple Virtualization | | | | | |
| Linux amd64 | | Microsandbox / KVM | | | | | |
| Linux arm64 | | Microsandbox / KVM | | | | | |
| Windows amd64 | | Microsandbox / WHP | | | | | |
| Windows arm64 | | Microsandbox / WHP | | | | | |

Pour chaque résultat, conserver les commandes, le code de sortie et les
assertions pertinentes. Masquer les clés, mots de passe, jetons, identifiants
de comptes et chemins personnels avant de partager une sortie. Ne pas joindre
les journaux bruts d'un laboratoire TLS : ils peuvent contenir les valeurs de
test envoyées aux serveurs.

## Parcours secrets

Ces parcours se qualifient **sans microVM** pour tout ce qui touche le magasin
et les invites : le magasin d'identifiants vit sur l'hôte. Ce qui concerne la
livraison exige un invité démarré, donc une plateforme qualifiée.

Préparer un projet jetable avec deux fichiers dotenv (un à la racine, un dans
un sous-répertoire) et une valeur de test révocable. **Ne jamais** utiliser une
valeur réelle : les captures et les sorties conservées ne doivent contenir
aucun secret.

1. **Import.** `secrets import --profile development --file .env` puis
   `--apply`. Attendu : l'aperçu masque les valeurs, signale les clés répétées,
   n'écrit rien ; `--apply` demande confirmation dans un terminal ; un script
   sans `--yes` ne doit pas écrire. Vérifier que les fichiers sources sont
   inchangés (comparer leur empreinte avant/après).
2. **Approbation proxy.** `secrets bindings approve … --destination <hôte>`.
   Attendu : l'approbation est enregistrée localement, jamais dans le dépôt ;
   `bindings list` la montre ; l'invité ne reçoit qu'un marqueur.
3. **Approbation lisible dans l'invité.** `… --delivery guest`. Attendu :
   l'avertissement est affiché ; le fichier du composant contient la valeur
   réelle ; il est en `0600` ; `bindings list` distingue les deux modes.
   Tester les deux issues, car elles ne portent pas sur les mêmes valeurs :
   - **doivent être livrées** et relues à l'identique — une apostrophe, deux
     antislashs consécutifs, une valeur finissant par un antislash, un chemin
     Windows (`C:\Users\…\`). Ces formes sont portées par l'encodage non quoté
     et ne doivent **pas** être refusées ;
   - **doivent être refusées**, en nommant la variable et la raison — un `$`,
     un retour chariot, une valeur en UTF-8 invalide, et une valeur commençant
     par une apostrophe. Ce sont les seules classes qu'aucune des deux formes
     ne porte dans le cas simple.
4. **Profils.** `secrets profile <nom>`, puis `--clear` alors que des liaisons
   restent approuvées : le refus est attendu. Une liaison d'un autre profil que
   l'actif doit faire échouer le démarrage, pas être ignorée.
5. **Rotation.** Remplacer la valeur dans le magasin, redémarrer, vérifier que
   la nouvelle valeur est livrée et que l'ancienne n'apparaît plus.
6. **Révocation.** `secrets bindings revoke`. Le message doit décrire le mode
   réellement approuvé ; après application, la valeur ne doit plus être lisible
   dans l'invité. Sur le mode proxy, l'invité garde un marqueur inerte.
7. **Magasin verrouillé.** Rendre le magasin indisponible (verrouiller la
   session, ou retirer l'accès au service) puis démarrer : le démarrage doit
   **échouer** avec un message explicite, jamais poursuivre en retirant la
   liaison — une liaison omise deviendrait l'état désiré et désinscrirait une
   inscription active.

### Terminal et annulation

À exécuter sur les invites d'import et d'approbation :

| Situation | Attendu |
| --- | --- |
| Terminal étroit (~40 colonnes) | Aucun débordement ; le libellé et la valeur attendue restent lisibles |
| Terminal large (~200 colonnes) | Aucun étirement ni alignement cassé |
| Entrée/sortie redirigées (non-TTY) | Repli sur un mode ligne ; aucune invite interactive ; `--yes` requis pour écrire |
| Ctrl-C à chaque invite | Rien n'est enregistré : ni approbation partielle, ni profil changé |
| Interruption au milieu d'une application | Une nouvelle exécution converge vers le même état (idempotence) |

Conserver une capture de l'aperçu d'import et de l'avertissement de livraison
lisible dans l'invité pour la revue UX, en masquant les valeurs.

### Matrice des magasins d'identifiants

À qualifier séparément du runtime, sur une session où le service répond.

| Plateforme | Magasin | `put` / `get` / `remove` | Valeur absente de `argv` | Verrouillage géré |
|---|---|---|---|---|
| macOS | Trousseau | | | |
| Linux | Secret Service | | | |
| Windows | Credential Manager | | | |

Un magasin absent ou non fonctionnel donne « non qualifié », jamais « réussi » :
les tests du magasin réel sont conditionnés à sa disponibilité et s'ignorent
ailleurs, y compris dans les conteneurs d'intégration continue.

### Credential Manager Windows : protocole avec le binaire installé

Ce protocole qualifie le vrai magasin Windows sans toolchain Go : les
commandes `codebox auth` appellent le même chemin que les tests
`TestRealStore…` (PowerShell, P/Invoke `advapi32` : `CredWriteW`,
`CredReadW`, `CredDeleteW` sur la cible `codebox/<type>`). Il répond à
l'incident #293 : sur Windows Server 2025, une lecture a échoué
(`credential not found`) immédiatement après une écriture acceptée, une
seule fois sur deux exécutions. La cause n'est pas établie ; ce protocole
est l'instrument pour la trancher sur des postes Windows 10/11 réels.

Prérequis : le binaire `codebox` installé, PowerShell, un poste Windows 10
ou 11 (amd64 ou arm64 natif). Aucune microVM n'est nécessaire : le magasin
vit sur l'hôte.

**Valeur de test uniquement.** Utiliser un marqueur synthétique, par
exemple `qa-wincred-marker-1`. Ne jamais utiliser une vraie clé : les
sorties conservées ne doivent contenir aucun secret. Si une vraie clé
OpenAI-compatible est déjà stockée, ne pas lancer ce protocole sur ce poste : il
écrase et supprime l'entrée `openai-compatible`.

1. Noter avant de commencer : édition et version de Windows, architecture
   (`$env:PROCESSOR_ARCHITECTURE`), type de session (console interactive,
   RDP ou SSH), session élevée ou non, version du CLI (`codebox version`).
2. État initial : `codebox auth status`. Noter la ligne `Native store:` et
   l'état du magasin. Un état `denied` ou `unavailable` arrête le
   protocole : c'est un échec de préparation, pas un résultat sur le
   cycle écriture/lecture.
3. Écriture :
   `Read-Host "Marqueur de test" -AsSecureString | ConvertFrom-SecureString -AsPlainText | codebox auth add openai-compatible --stdin`.
   Saisir `qa-wincred-marker-1` à l'invite masquée. La valeur n'apparaît
   ni à l'écran, ni dans la ligne de commande, ni dans l'historique
   PowerShell. `ConvertFrom-SecureString -AsPlainText` (PowerShell 7+)
   rend le texte au pipe ; sur Windows PowerShell 5.1, utiliser
   `[System.Net.NetworkCredential]::new("", $m).Password` après
   `$m = Read-Host "Marqueur de test" -AsSecureString`. Attendu : message
   `Identifiant "openai-compatible" enregistré dans le magasin credential-manager`, code de
   sortie 0. Noter l'horodatage.
4. Relecture immédiate : `codebox auth status`. Attendu : la ligne
   `openai-compatible: enregistré` sous `Magasin natif :`. Noter l'horodatage et le délai
   écoulé depuis l'écriture.
5. Suppression : `codebox auth remove openai-compatible`. Attendu : `Identifiant
   "openai-compatible" supprimé du magasin credential-manager`. Puis
   `codebox auth status` doit montrer `openai-compatible: absent`.
6. Répéter les étapes 3 à 5 une seconde fois, consécutivement, en
   saisissant `qa-wincred-marker-2` à l'invite masquée. Les deux cycles
   complets doivent passer dans la même session.
7. Valeur absente de `argv` et de l'historique : la commande de l'étape 3
   passe la valeur par stdin, jamais en argument de `codebox`. Comme la
   saisie est masquée, le marqueur ne figure pas non plus dans la ligne de
   commande. Vérifier que l'historique PowerShell
   (`Get-History` ou le fichier PSReadLine) ne contient que la commande
   avec `Read-Host`, sans le marqueur, et que les sorties conservées ne
   contiennent aucune valeur. L'historique du shell prouve ce qui a été
   tapé, pas ce que le processus a reçu en argument : la garantie `argv`
   vient du chemin stdin, pas de l'historique.

**Signatures d'échec à distinguer** (les noter telles quelles, avec
l'horodatage) :

- `openai-compatible: absent` immédiatement après une écriture acceptée : c'est
  la signature #293. La lecture a répondu « entrée absente » juste après
  une écriture acceptée ; l'adaptateur ne distingue pas ce cas d'une
  entrée réellement absente (le script mappe ERROR_NOT_FOUND, code Win32
  1168, vers cette réponse). Dans les tests Go du spike, la même
  condition apparaissait sous la forme `Get: credential not found`.
  Noter le délai entre les deux commandes et le type de session.
- `denied: exit 2` : le magasin refuse l'opération. C'est un refus
  d'accès, pas une entrée absente ; ne pas le confondre avec la signature
  ci-dessus.
- `unreadable (...)` : toute autre erreur de lecture. Conserver le
  message complet.
- Un test ignoré ou une sonde sans réponse n'est jamais un passage.

**Règle de qualification** : la ligne Windows de la matrice ci-dessus
n'est marquée qualifiée qu'après deux cycles complets consécutifs
passants, sur une édition Windows 10/11, avec les horodatages et le type
de session consignés. Un résultat sur Windows Server ne qualifie pas les
cibles Windows 10/11 ; il est consigné séparément. Reporter le résultat
réel dans `docs/plateformes.md` et joindre les sorties (sans valeur) au
ticket de qualification.

## Qualification ACP et VS Code

Sur chaque hôte Microsandbox explicitement visé par la prise en charge ACP :

1. Exécuter le test natif opt-in du transport non-TTY :
   `CODEBOX_ACP_NATIVE=1 go -C apps/codebox test -race ./internal/codebox -run '^TestACPNativeStreamRoundtrip$' -count=1 -v`.
   Vérifier la conservation exacte des octets et la suppression de la microVM jetable.
2. Avec un client JSON-RPC qui attend la réponse `initialize` avant d'envoyer
   `session/new`, lancer `codebox acp` sur un projet jetable. Vérifier ACP v1,
   la réception d'un `sessionId`, la sortie avec uniquement des lignes JSON-RPC
   et la sortie avec le code 0. Arrêter et supprimer la microVM ensuite.
3. Pour la qualification VS Code, suivre intégralement [VS Code et ACP](vscode.md) :
   réponse en flux, annulation, reprise de session, modification limitée à
   `/workspace`, export relu et nettoyage. Une réussite du handshake ne vaut
   pas qualification de l'interface graphique.

## Fumée pré-release macOS Apple Silicon

Les runners GitHub Actions `macos-15` n'exposent pas la virtualisation imbriquée
(`Hypervisor.framework`) : la preuve réelle d'une microVM `libkrun`, de `kqueue`
sur stdin (`curl | sh`) et de `AttachInteractive` sur macOS s'exécute donc sur
un poste Apple Silicon avant de fusionner une PR de publication `release-please`.

Depuis un checkout de la révision candidate sur Mac Apple Silicon :

```bash
bash apps/codebox/tests/integration/qualification/macos-prerelease-smoke.sh --report /tmp/macos-smoke.md
```

Le script crée un `HOME`, un `MSB_HOME` et un dépôt Git temporaires jetables,
scelle l'accès au Trousseau hôte, n'utilise que des marqueurs synthétiques,
nettoie toute sandbox créée en sortie et produit un rapport Markdown rédigé
(prêt à joindre à la PR de release) couvrant :

1. inventaire binaire/plateforme/commit (`--binary` accepte aussi un binaire déjà compilé) ;
2. installateur POSIX pipé (`curl | sh`) et contrôle `kqueue` sur `fd 0` (#560) ;
3. parcours PTY sur le vrai binaire (`apps/codebox/tests/e2e`, lorsqu'il est présent) ;
4. garde lecture seule de `codebox doctor --runtime microsandbox`, `codebox init --yes` et non-chargement de `.env` ;
5. démarrage réel `libkrun` avec le binaire candidat (`codebox start --runtime microsandbox`), exclusion `.env`, attachement PTY `30x90` via `codebox shell --runtime microsandbox`, arrêt/redémarrage, persistance, `codebox workspace export` et nettoyage (`codebox clean --runtime microsandbox`) ;
6. en option (`--with-guest-agents`), un projet isolé configuré sur l'agent Pi (`codebox init --agent pi`, démarrage, `pi --version` en PTY et nettoyage).

En CI, `test-macos-prerelease-smoke.sh` valide la syntaxe, les gardes de
plateforme, l'isolation et la rédaction du rapport en mode `--dry-run` ; ce
contrôle CI ne remplace jamais une exécution réelle sur Apple Silicon.

## Interprétation

- CI verte prouve les cas exécutés par ses jobs, pas la disponibilité d'un
  hyperviseur ni le fonctionnement d'une microVM.
- Un échec avant le démarrage du runtime est un échec de préparation, pas une
  preuve sur le comportement invité.
- Une combinaison sans preuve reste « non qualifiée » ; ne pas l'annoncer
  comme supportée sur la seule base d'une compilation native.
- Toute violation du filtre de transfert, tout montage hôte présent dans un
  chemin Microsandbox scellé, toute mutation par `doctor` ou toute fuite de
  secret bloque la qualification jusqu'à correction et nouvelle exécution.
