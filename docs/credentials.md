# Identifiants et secrets

## Protection des identifiants par runtime

Le niveau d'isolation ne détermine pas à lui seul ce qu'un agent peut lire : c'est le runtime qui décide si la clé de la plateforme d'inférence est substituée à la frontière réseau ou déposée en clair dans la sandbox.


| Runtime | Injection protégée | Portée |
|---|---|---|
| Microsandbox | Oui, en `backend` **et** en `full` | La clé n'existe que côté poste ; la sandbox reçoit un placeholder (`$MSB_OPENAI_COMPATIBLE_API_KEY`, `$MSB_MISTRAL_API_KEY`, …), remplacé par le proxy réseau uniquement vers l'hôte de la plateforme configurée |
| agent-vm | Non | La clé est lisible dans la sandbox, en `backend` comme en `full` |

Les clés de toutes les plateformes d'inférence (compatible OpenAI et Mistral AI)
suivent la même règle par runtime : substituées par le proxy vers leur seul hôte
sur Microsandbox, lisibles dans la sandbox sur agent-vm (l'acquittement
`--acknowledge-guest-credentials` couvre l'ensemble des clés d'inférence).

Sur Microsandbox, le secret est déclaré via l'API de secrets du runtime et la substitution réseau se fait à la frontière : passer en `full` place le TUI dans la microVM sans exposer la clé pour autant. Une sandbox créée par une version antérieure, qui persistait la clé en clair dans l'environnement de la sandbox, est refusée au démarrage avec la commande de recréation à lancer ; l'ancienne valeur ne peut pas être remplacée sur place. Si l'environnement de la sandbox ne peut pas être relu, le démarrage est refusé de la même façon : sans cette lecture, rien ne distingue une sandbox saine d'une sandbox qui expose encore la clé.

Sur agent-vm, les secrets ne passent jamais par la ligne de commande : en mode `full` ils sont transmis par un fichier `0600` copié dans la sandbox, et le TUI les lit depuis ce fichier. Le fichier porte aussi la configuration des providers d'inférence, sans quoi le TUI n'aurait pas de modèle à utiliser. Ce runtime n'a pas de proxy audité : la clé y est en clair dans la sandbox, quel que soit le niveau d'isolation. Le démarrage l'exige donc explicitement : sans `--acknowledge-guest-credentials`, `start` est refusé ; avec, l'avertissement reste affiché à chaque démarrage. Réservez-le aux travaux qui n'ont pas besoin de la clé, ou traitez la sandbox comme portant un identifiant vivant.


## Stockage global des identifiants (`auth`)

`codebox auth` stocke les identifiants globaux dans le plugin de magasin d'identifiants actif (par défaut le trousseau natif de l'OS — `keychain` sur macOS, `wincred` sur Windows, `secret-service` sur Linux — ou le magasin `file`), jamais dans un fichier projet ni un profil shell. Le magasin peut être sélectionné explicitement via `--credential-store <id>`, `CODEBOX_CREDENTIAL_STORE` ou `credentialStore.id` dans `settings.json` (voir `codebox plugins`). Les commandes :

```bash
codebox auth add [openai-compatible|mistral|github|context7|<kind>:<host>]   # saisie masquée interactive (ou --stdin pour un pipe)
codebox auth status                         # état du trousseau, jamais les valeurs
codebox auth remove [openai-compatible|mistral|github|context7|<kind>:<host>] # révocation puis suppression
codebox auth use-fallback [openai-compatible|mistral|github|context7|<kind>:<host>] # enregistre qu'une valeur déjà stockée vit dans le fichier
```

Le secret ne passe jamais par la ligne de commande (argv) : la saisie interactive est masquée, `--stdin` lit une ligne sur l'entrée standard. Sur les postes sans trousseau natif (Linux headless sans Secret Service), `--fallback` ou `--credential-store file` écrit un fichier JSON `0600` dans le répertoire de configuration — **jamais créé implicitement** : sans consentement explicite (`auth add --fallback`), toute écriture échoue.

L'ordre de résolution de la clé au démarrage est détaillé plus bas. Les identifiants restent référencés par nom (`credentialRef`) dans la configuration gérée ; la valeur ne figure jamais dans `settings.json`, `project.json` ni les exports.

Un trousseau natif indisponible ou verrouillé est une erreur explicite au démarrage, jamais un repli silencieux vers le fichier : ce fichier peut détenir un identifiant périmé ou différent précisément quand l'attendu ne peut pas être vérifié. Seul un « introuvable » (aucune entrée) poursuit vers le repli consenti.

Pour que ce contrat ne rende pas inatteignable une valeur que vous avez délibérément placée dans le fichier, chaque écriture **enregistre** le stockage qui l'a reçue (état du poste, `credential-stores.json`, sans aucune valeur). Au démarrage, un identifiant enregistré comme stocké dans le fichier est lu **directement dans le fichier**, sans sonde du trousseau natif : sur un poste sans session D-Bus, un `secret-tool` incapable de démarrer ne bloque donc plus la lecture d'une valeur que vous avez stockée avec `--fallback`. Un identifiant enregistré comme natif ne change rien, puisque le trousseau natif est déjà en tête de l'ordre ci-dessous ; et sans enregistrement, l'ordre documenté s'applique tel quel, erreur explicite comprise. `auth use-fallback` enregistre ce choix pour une valeur déjà présente dans le fichier, sans redemander le secret.

La rotation est détectée sans jamais toucher la valeur : `auth add` incrémente un compteur par identifiant (état du poste, non secret), et la synchronisation compare ce compteur — remplacer une clé sur une instance saine planifie un rafraîchissement au lieu du no-op.


## Résolution des clés d'inférence

Au démarrage d'un runtime, la clé d'une plateforme compatible OpenAI par défaut est résolue dans l'ordre :

1. `credentialRef` : `CODEBOX_CREDENTIAL_REF` > `credentialRef` du
   manifeste projet > celui des réglages utilisateur. Une référence qui ne
   nomme rien dans le trousseau est une erreur explicite, jamais un repli
   silencieux.
2. La variable d'environnement `OPENAI_COMPATIBLE_API_KEY`.
3. L'identifiant `openai-compatible` (ou `openai-compatible:<hôte>`) du trousseau.

Sur Microsandbox, la valeur n'est jamais persistée : la liaison est une
référence à une variable d'environnement du poste re-résolue à chaque démarrage
(voir [le document de décision dédié](decisions/2026-09-24-microsandbox-credential-transport.md)).
Les liaisons optionnelles (`github`, `context7`) exigent une
approbation par projet (`codebox bindings approve`), enregistrée dans
l'état local du poste — jamais dans le repo.


## Références par provider et par projet

Chaque provider peut déclarer une `credentialRef` dans ses métadonnées non
secrètes. Le manifeste projet peut aussi enregistrer la liste des providers
choisis, ce qui permet à deux projets d'utiliser des providers différents tout
en réutilisant une clé déjà stockée sur le poste. La valeur reste toujours dans
le trousseau.

Pour Mistral AI et toute plateforme compatible OpenAI, une référence prend
la forme `<kind>:<host>` : `mistral:api.mistral.ai`, `openai-compatible:api.openai.com`
ou par exemple `openai-compatible:openrouter.ai`. Ces références sont acceptées par
`codebox auth add` et `codebox auth remove` pour faire tourner ou révoquer la clé
réellement utilisée, avec la même révocation avant suppression que les entrées
fixes. Le provider et l'hôte doivent correspondre à
la référence ; sinon la résolution échoue avant de lire le moindre secret. Une
référence explicite absente du trousseau échoue également, sans retomber sur une
variable d'environnement ou une autre clé.

Sans référence explicite, la résolution suit pour les plateformes à hôte fixe
(Mistral) et pour les réglages locaux du poste : variable d'environnement du
provider, puis entrée fixe du trousseau. En revanche, une plateforme compatible
OpenAI déclarée dans le manifeste d'un projet sans `credentialRef` est refusée
avant toute lecture d'identifiant ou requête catalogue si les réglages locaux du
poste n'utilisent pas déjà la chaîne héritée pour exactement le même hôte
canonique : un repo ne peut donc jamais rediriger `OPENAI_COMPATIBLE_API_KEY` ni
l'entrée héritée `openai-compatible` vers un hôte non approuvé. Aucune migration
ne copie une clé vers une nouvelle entrée. La décision détaillée et les
garanties de récupération sont décrites dans
[Provider et références d'identifiants par projet](decisions/2026-11-20-provider-project-credentials.md).

## Liaisons d'identifiants (`bindings`)

Sur Microsandbox, les identifiants sont injectés par le proxy de secrets : la valeur brute n'est jamais persistée (ni dans la base du runtime, ni dans l'environnement de la sandbox) — la liaison est une référence à une variable d'environnement du poste, re-résolue à chaque application et à chaque démarrage. Chaque plateforme connectée a une liaison obligatoire, limitée à son propre hôte : `OPENAI_COMPATIBLE_API_KEY` vers l'hôte de l'URL de base configurée (par défaut `api.openai.com`), `MISTRAL_API_KEY` vers `api.mistral.ai`. Ces hôtes sont disjoints : une clé ne peut jamais être substituée vers la destination d'une autre plateforme. `github` et `context7` restent **optionnelles et approuvées projet par projet** :

```bash
codebox bindings list              # liaisons connues, approbations, état du stockage
codebox bindings approve github    # autorise la liaison github pour ce projet
codebox bindings revoke github     # retire l'approbation et révoque l'instance du projet
```

L'approbation est un enregistrement local au poste (`~/.local/state/codebox/instances/<instance>/bindings.json`) : elle n'est jamais versionnée et ne voyage pas avec un clone. Les hôtes autorisés sont disjoints entre liaisons, donc une liaison ne peut pas être substituée vers la destination d'une autre.

## GitHub dans la sandbox

Le workflow est optionnel et limité à Microsandbox. Stocke d'abord le token,
puis active le workflow pendant l'initialisation du projet :

```bash
codebox auth add github
codebox init --github
```

L'approbation reste locale au poste ; elle n'apparaît ni dans le manifeste ni
dans le repo. Pour un projet déjà initialisé, utilise
`codebox bindings approve github` après avoir stocké le token. Sans
approbation locale, `gh` n'est pas installé par codebox. Pour désactiver un
accès déjà approuvé : `codebox bindings revoke github`.

L'étape GitHub de `init` vérifie sur son propre écran et affiche un écran
distinct par situation :

- **repo et token avec les bons droits** : le repo détecté et le compte du
  token sont affichés, puis la question d'autorisation, qui répond **Oui** par
  défaut. Les droits annoncés sont réellement vérifiés : la lecture du repo,
  le rôle d'écriture, et la permission Pull requests dont dépend la pull
  request en draft promise à l'écran. Le rôle d'écriture ne suffit pas à
  lui seul : un token peut push sur le repo sans pouvoir ouvrir de pull
  request ;
- **projet non relié à GitHub** : l'écran explique que les modifications se
  récupèrent avec `codebox workspace apply`, et propose de continuer ou de
  quitter pour relier le projet ;
- **repo détecté mais aucun token enregistré** : l'écran propose d'ajouter un
  token maintenant (même écran qu'au `setup`) ou de le faire plus tard ;
- **vérification impossible** : réseau injoignable ou quota GitHub atteint.
  L'écran le dit et propose `Revérifier`, plutôt que de conclure à tort à un
  problème de droits ;
- **token présent mais droits insuffisants** : l'écran distingue quatre causes
  — le token n'a pas accès au repo, il lui manque Contents et Pull requests en
  écriture, l'organisation n'a pas encore approuvé le token, ou GitHub ne
  l'accepte plus — puis propose `Revérifier` ou `Continuer sans GitHub`.

`Revérifier` relance la vérification sans quitter l'assistant : une correction
faite sur GitHub est prise en compte immédiatement, et aucune réponse déjà
donnée n'est perdue. `--github` applique la même vérification avant d'écrire
quoi que ce soit : sans `origin`, sans token, ou avec des droits insuffisants,
la commande échoue en nommant la cause.

Au premier lancement approuvé, codebox installe GitHub CLI 2.100.0 dans la
microVM uniquement, vérifie son hash, puis teste l'authentification,
l'accès au repo et le rôle d'écriture du compte. Le checkout du poste n'est jamais monté :
la branche de la sandbox est basée sur la branche par défaut du repo. **La préparation
refuse tout fichier nouveau ou modifié de la copie filtrée par rapport à cette
branche distante.** Elle liste les chemins concernés et ne crée ni commit
automatique ni branche publiable. Copier un fichier dans la sandbox
n'autorise pas sa publication sur GitHub, même si le filtre de secrets l'accepte.
Les fichiers de configuration générés par `init` (`.codebox/project.json`,
`.codebox/lock.json` et `AGENTS.md`) qui n'existent pas encore sur la branche
distante restent lisibles dans le workspace de la sandbox mais sont exclus de
l'index Git de la sandbox via `.git/info/exclude` : ils ne bloquent pas le premier
lancement et ne deviennent jamais publiables automatiquement. En revanche, si
l'un de ces fichiers existe déjà sur la branche distante avec un contenu
différent, ou si d'autres fichiers locaux ne sont pas encore pushés, la
préparation refuse et indique de les commiter et push sur le poste avant de
relancer `codebox`.

Pour éviter que la simple mention du marqueur inerte `$MSB_GITHUB_TOKEN` dans
une sortie de commande ne déclenche un blocage `secret_policy_denied` vers le
provider d'inférence, la liaison `github` autorise uniquement le passage du
marqueur inchangé (`AllowPlaceholderFor`) vers les hôtes d'inférence configurés ;
la valeur réelle du token n'est jamais substituée ailleurs que vers GitHub.

Relis les fichiers sur ton poste et décide séparément de leur publication.
La préparation GitHub exige actuellement une copie sans ajout ni modification
par rapport à la branche distante par défaut : elle ne reprend pas une branche
de fonctionnalité divergente et ne regroupe plus les changements locaux dans un
commit. Pour continuer à travailler sans publication GitHub, retire l'autorisation
avec `codebox bindings revoke github`, puis relance `codebox`. Les fichiers et
l'historique de la sandbox sont conservés lors du refus.

**Rafraîchissement d’un environnement déjà préparé :** `workspace sync` transfère
les fichiers filtrés dans la sandbox, mais ne les committe plus automatiquement sur
la branche publiable. Cette opération s’arrête avant le `git add` de la copie :
les fichiers transférés restent non commités et récupérables avec `workspace
apply`. Les commits faits par l’agent ne sont pas modifiés.

**Limite de la comparaison :** les fichiers déjà présents sur la branche distante
mais absents de la copie filtrée restent préservés, comme auparavant. Une absence
due au filtre ou à une suppression locale n'est pas interprétée comme une
suppression à publier. La branche préparée n'est donc pas une copie exacte du
dossier du poste. Si la sandbox contient des modifications non commitées, la préparation
s'arrête sans les écraser.
L'historique antérieur de la sandbox est conservé dans une branche locale
`<branche-sandbox>-snapshot-backup` : les commits antérieurs restent accessibles
localement, mais ne sont pas ajoutés à l'historique de la branche publiable.
Seul le contenu déjà présent sur la branche distante est accepté. L’origine et
les marqueurs de préparation sont publiés ensemble. Lors d’un lancement sain
sans changement de configuration, le marqueur de contrôle est vérifié avant les
autres mises à jour de la sandbox, même si le token GitHub manque ou que son trousseau
est indisponible. Un changement d’origine approuvée est
refusé avant un redémarrage ; relis et exporte les changements de la sandbox avant
de recréer l'environnement.

**Environnements préparés par une ancienne version :** la présence de l'ancien
marqueur GitHub ne suffit pas à reprendre. Sans le nouveau marqueur de contrôle,
codebox refuse la préparation et conserve les références et les fichiers ; il
ne réécrit pas l'historique pour retirer un éventuel commit d'instantané. Retire
l'accès GitHub avec `codebox bindings revoke github` pour reprendre sans
publication. `codebox workspace apply` récupère les modifications non commitées,
mais ni `apply` ni `export` ne récupèrent les changements déjà commités dans
la sandbox ([suivi de cette limite : #313](https://github.com/etalab-ia/codebox/issues/313)).
Sauvegarde et relis aussi ces commits avant toute recréation. Cette
protection ne retire pas les fichiers qui auraient déjà été pushés sur GitHub.

La préparation ne publie rien automatiquement. Après revue des changements
dans la sandbox, l'agent peut push sa branche puis ouvrir une PR en draft :

```bash
git push -u origin HEAD
gh pr create --draft
```

Pour un token fine-grained, accorde `Contents: read and write` et
`Pull requests: read and write` sur le seul repo concerné ; une organisation
peut aussi exiger son approbation. Le rôle du compte est vérifié à l'initialisation,
mais GitHub applique aussi les permissions propres au token lors du push et de
la création de PR. Le GitHub CLI du poste n'est pas utilisé.

## Importer les secrets applicatifs

L'import commence par une preview :

```bash
codebox secrets import --profile development --file .env --file apps/api/.env.local
codebox secrets import --profile development --file .env --apply
```

Dans un terminal, l'assistant peut proposer les fichiers dotenv du projet et
des sous-projets ; aucun fichier n'est importé automatiquement. Les chemins
doivent rester dans la racine canonique du projet. Les liens symboliques et
les répertoires usuels de dépendances/build sont exclus de la découverte. En
mode non interactif, indique chaque `--file`. La preview masque les valeurs et
signale les clés répétées ; la dernière définition prévaut. `--apply` demande
confirmation dans un terminal ; un script doit utiliser `--yes` explicitement.

Le périmètre est **checkout projet → profil → fichier/composant → variable**.
Deux projets, profils ou fichiers ayant le même nom de variable restent
distincts. Les aliases symboliques de la même racine convergent ; deux clones
différents ne partagent pas leurs secrets implicitement. Le manifeste projet
ne reçoit ni valeurs ni références locales. Les fichiers sources ne sont pas
modifiés.

Le parseur utilise le dialecte `go-rotini` sans expansion : `$VAR`, `${VAR}` et
`$(...)` restent des valeurs littérales ; aucune variable d'environnement
n'est lue et aucune commande exécutée. Les affectations `KEY=value` et la forme
YAML `KEY: value` sont acceptées, avec le préfixe `export` et des valeurs
entre guillemets doubles ou simples ; les fins de ligne LF, CRLF et CR isolé
séparent les affectations, et un BOM UTF-8 en tête de fichier est accepté.
Un refus nomme la variable et la règle en cause dès que la variable peut être
identifiée et répétée sans risque : un retour chariot isolé au milieu d'une
valeur, une valeur entre backticks, ou un nom de variable hors lettres,
chiffres et tiret bas (chiffre initial interdit, 128 caractères au plus).
Quand le nom ne peut pas être répété sans risque — trop long, ou susceptible
d'être du texte collé plutôt qu'un nom — ou quand la faute n'appartient à
aucune variable identifiable, le refus nomme la règle seule ou reste générique ;
aucun refus ne cite jamais une valeur. La taille d'un fichier est plafonnée à
1 MiB ; chaque valeur à 951 octets UTF-8 pour que son enveloppe base64, encodée
en UTF-16 par Windows Credential Manager, reste dans sa limite de 2 560 octets.

L'import stocke uniquement les valeurs : il n'approuve aucune destination,
n'active pas de liaison proxy et ne livre aucun fichier à la sandbox. `--fallback`
choisit explicitement le fichier JSON local propriétaire (`0600`), qui n'est
pas chiffré par codebox.

## Secrets de développement partagés (`secrets login`, `init`, `push`, `members`)

Ces commandes servent uniquement des secrets de développement. Les secrets de
production et les secrets de CI/CD restent hors du périmètre de codebox.

```bash
codebox secrets login                 # navigateur, ProConnect avec 2FA
codebox secrets login --terminal      # session SSH : code à coller
codebox secrets check
codebox secrets init
codebox secrets push
codebox secrets members list
codebox secrets members add alice.martin@numerique.gouv.fr
codebox secrets logout [--terminal]
```

`secrets init` écrit dans `.codebox/project.json` le bloc `secrets` (`source: "gateway"`,
configuration du projet distant et indications de liaison). Ce fichier ne contient aucune
valeur secrète et n'autorise aucun accès : l'approbation des destinations reste enregistrée
sur le poste, dans `bindings.json`. Si un manifeste déclare une source de secrets absente
ou exclue à la compilation (par exemple `-tags no_gateway_secrets`), le lancement échoue
fermé. Au démarrage, une déclaration nouvelle ou modifiée bloque le lancement jusqu'à une
approbation explicite avec `codebox secrets bindings approve`. Un terminal affiche un seul
écran de confirmation récapitulatif ; un script reçoit une erreur explicite.

Le token de session ProConnect est conservé dans le trousseau natif de l'OS sous
une entrée dédiée. `codebox auth` ne peut pas l'écrire. Les valeurs sont
résolues une seule fois par démarrage, restent en mémoire sur le poste, puis
suivent les modes de livraison existants : proxy avec destinations approuvées,
ou fichier lisible dans la sandbox après une approbation distincte. `Recover`
utilise le même ensemble de valeurs et conserve la règle de compatibilité des
enregistrements persistés.

Le token d'identité ProConnect vérifié est conservé séparément dans le même
trousseau natif pour permettre la déconnexion. Il n'est jamais écrit dans les
journaux d'audit. `codebox secrets logout` supprime les deux identifiants locaux,
puis ouvre la déconnexion ProConnect dans le navigateur avec le token
d'identité, un état aléatoire à usage unique et l'URL de retour enregistrée.
Avec `--terminal`, la commande affiche l'URL à ouvrir au lieu de lancer un
navigateur. Cette URL passerelle est opaque et temporaire : le token d'identité
n'apparaît ni dans les arguments du navigateur ni dans la sortie du terminal.
Le retour ProConnect est accepté uniquement si son état correspond
à une déconnexion encore en cours. Si ProConnect ou la passerelle est
injoignable, la suppression locale aboutit quand même et la commande signale
que la déconnexion distante n'a pas démarré.

## Exposer un secret importé à la sandbox (`secrets bindings`)

Importer ne donne aucun accès. L'étape séparée qui autorise le proxy à exposer
une valeur est l'approbation de liaison, enregistrée localement au poste :

```bash
codebox secrets profile development
codebox secrets bindings approve development .env API_KEY --destination api.example.com
codebox secrets bindings list
codebox secrets bindings revoke development .env API_KEY
```

`--destination` est répétable. Approuver une destination **est** la décision de
sécurité : c'est ce qui autorise la substitution de la valeur vers ces hôtes et
nulle part ailleurs. L'approbation vit dans l'état local du poste, jamais dans
le repo, donc elle ne suit pas un clone. Une même destination peut être
partagée par plusieurs liaisons : la qualification native montre que
l'autorisation reste propre à chaque liaison.

La variable de la sandbox est dérivée du composant et du nom (`JC_API_KEY` pour
`.env`, `JC_APPS_API_API_KEY` pour `apps/api/.env`), sauf `--guest-env`
explicite. Les noms réservés aux liaisons système (`OPENAI_COMPATIBLE_API_KEY`,
`MISTRAL_API_KEY`, `GITHUB_TOKEN`, `CONTEXT7_API_KEY`) sont refusés : deux
liaisons ne doivent jamais se disputer une variable.

Dans la sandbox, la variable contient un marqueur opaque sans dollar
(`__CODEBOX_SECRET_…__`), jamais la valeur. Le choix de ce marqueur est
qualifié : les chargeurs dotenv usuels suppriment une référence `$MSB_…` non
définie, y compris entre guillemets, alors qu'un marqueur opaque survit aux
modes testés (voir `apps/codebox/tests/integration/project-secrets/`).

Le profil actif est explicite : `secrets profile <name>` sélectionne le seul
profil livré, et `--clear` est refusé tant que des liaisons restent approuvées,
car cet état ferait échouer chaque démarrage. Une liaison approuvée dont la
valeur importée a disparu, ou dont le trousseau est verrouillé, **bloque le
démarrage** au lieu d'être ignorée : omettre une liaison la transformerait en
état désiré, et le runtime retirerait alors une inscription active.

Retirer une approbation (`revoke`) supprime l'accès de la sandbox, pas la valeur
importée ; l'inscription proxy est retirée à la prochaine application, et la
sandbox conserve un marqueur inerte jusqu'au redémarrage.

## Secrets lisibles dans la sandbox (`--delivery guest`)

Certaines valeurs ne peuvent pas passer par le proxy réseau, parce que
l'application les consomme localement : un mot de passe de base de données, une
clé de signature. Il n'y a alors aucune requête sortante à réécrire, donc la
valeur réelle doit exister dans la sandbox. C'est un mode **distinct**, approuvé
séparément :

```bash
codebox secrets bindings approve development .env DB_PASSWORD --delivery guest
```

Ce mode n'est pas le mode protégé, et l'approbation affiche l'avertissement
correspondant :

- tout ce qui tourne dans le sandbox, **y compris l'agent**, peut lire la valeur ;
- elle reste lisible aussi longtemps que le sandbox la détient ;
- un instantané pris pendant qu'elle est livrée la capture, et supprimer le
  fichier ensuite ne nettoie pas cet instantané.

Le mode par défaut (`--delivery proxy`, ou sans option) reste la protection par
proxy : la valeur ne franchit jamais la frontière. Les deux modes sont
exclusifs — une liaison lisible dans la sandbox n'a ni destination ni variable
de sandbox, puisque rien n'est substitué vers un hôte — et il n'existe **aucun
repli automatique** de l'un vers l'autre : une valeur n'est jamais lisible dans
la sandbox sans une approbation explicite.

Deux encodages sont utilisés selon ce que la valeur contient. Les guillemets
simples sont la forme par défaut : ils portent exactement les retours à la
ligne, les espaces, `#`, les guillemets doubles et l'accent grave. Ils ne
portent **pas** l'apostrophe : on ne peut pas l'échapper dans une valeur quotée,
si bien que `godotenv` refuse le fichier entier et que `python-dotenv` lit de
travers. Un guillemet **double** en première position ne gêne pas les
guillemets, eux : la forme quotée le porte, seule la forme brute y verrait
l'ouverture d'une valeur quotée. Quand les guillemets ne suffisent pas — deux
antislashs consécutifs, une valeur qui se termine par un antislash, une
apostrophe, ou une apostrophe à côté de l'un de ces cas — la valeur est écrite
**sans guillemets**. Dans une
valeur non quotée, aucun des trois chargeurs ne traite les antislashs : les deux
formes y passent donc verbatim. C'est ce qui rend livrables les chemins Windows
et UNC (`C:\Users\`, `\\serveur\partage\`) et toute valeur terminée par un
séparateur de répertoire que les guillemets altéreraient ou feraient refuser le
fichier entier.

La forme brute a ses propres limites : un `#`, un `$`, un retour à la ligne,
un retour chariot, un guillemet simple ou double **en première position**, une
valeur encadrée par deux accents graves, ou un caractère que les chargeurs
suppriment en début ou en fin de valeur y sont refusés. Les guillemets et
l'accent grave sont **positionnels, pas interdits** : en position intérieure ou
finale ce sont des
octets ordinaires. Une apostrophe intérieure ou finale (`it's`, `O'Brien`)
passe donc brute, car les guillemets ne la portent jamais ; elle n'est refusée
que si la forme brute la refuse aussi — apostrophe en première position, ou
accompagnée d'un autre obstacle brut (`$`, retour à la ligne, retour chariot,
caractère rogné en bord de valeur). Un antislash final ou une paire d'antislashs
n'est **pas** un obstacle, c'est la raison d'être de la forme brute : `it's a\\b`
et `C:\Users\O'Brien\` passent bruts. Le jeu accepté a été mesuré, pas
supposé, contre les trois chargeurs pinnés. Le **non-ASCII est accepté** : une
valeur non quotée n'est jamais décodée, donc `C:\Répertoire\` ou `naïve\`
passent octet pour octet. Seuls restent **refusés** à l'approbation les cas
qu'aucune des deux formes ne porte. Le refus est une **conjonction**, pas une
liste de caractères : il faut que les guillemets ne puissent pas porter la
valeur **et** que la forme brute la refuse aussi. Les guillemets sont mis en
échec par un retour chariot, une apostrophe, un `$`, une paire d'antislashs ou
un antislash final ; la forme brute est refusée par un `$`, un `#`, un retour à
la ligne, un retour chariot, une valeur vide, un guillemet simple ou double en
première position, une valeur encadrée par deux accents graves, ou un caractère
que les chargeurs rognent en bord de valeur. Sont donc refusés, entre autres :
un `$`, un retour chariot, un guillemet double en première position **dans une
valeur que les guillemets ne portent pas déjà**, une apostrophe en première
position (elle fait échouer les guillemets à elle seule), une apostrophe
accompagnée d'un autre obstacle brut, une paire d'antislashs suivie d'un `#` ou
d'un retour à la ligne, une valeur encadrée par deux accents graves quand les
guillemets ne peuvent pas la porter, et une séquence UTF-8 invalide. Le refus
nomme la variable et la raison ; une valeur refusée est un désagrément, une
valeur silencieusement modifiée est un incident qui se produit loin d'ici. Pour
ces valeurs, la livraison par proxy reste la bonne réponse dès lors que
l'application joint le service par le réseau.

Le fichier livré est écrit en `0600`, et la restriction est appliquée au fichier
temporaire **avant** le renommage : le runtime crée les fichiers en `0644`, donc
restreindre après coup laisserait une fenêtre pendant laquelle le secret serait
lisible par tous les comptes de la sandbox. Un fichier qui contient une valeur
réelle porte un avertissement en tête, et `codebox secrets bindings list`
distingue les deux modes.

## Fichiers dotenv générés dans la sandbox

À chaque démarrage, les liaisons approuvées sont aussi écrites dans le
workspace de la sandbox, à l'emplacement de leur composant :

```
/workspace/.env
/workspace/apps/api/.env
```

Chaque fichier ne contient que les marqueurs opaques des variables approuvées
pour ce composant, précédés d'un en-tête `# codebox managed: do not edit`.
Les composants gardent des fichiers distincts : l'ordre de chargement du
framework est donc préservé, et deux sous-projets qui définissent la même
variable ne se mélangent pas. Un composant sans liaison approuvée ne produit
aucun fichier, pour ne pas masquer un fichier fourni par le projet.

codebox n'écrase jamais un fichier qu'il n'a pas écrit. Si un `.env` fourni
par le projet occupe la cible, la publication est **refusée** avec le chemin
concerné, au lieu de détruire votre contenu. Les écritures passent par un
fichier temporaire puis un renommage, et un fichier géré dont l'approbation est
retirée est supprimé au démarrage suivant — la suppression revérifie l'en-tête
au moment d'agir, pour ne jamais effacer un fichier que vous auriez mis à la
place.

L'inventaire de ce que le sandbox contient réellement (variables de la sandbox et
fichiers gérés) est conservé localement au poste, à côté des approbations
(`~/.local/state/codebox/project-secrets/<projet>/applied.json`). Il est relu
à chaque application : c'est ce qui permet à une révocation de désinscrire
effectivement la liaison, y compris après un `restart`.

Ces fichiers ne contiennent jamais de valeur : seulement les mêmes marqueurs que
les variables d'environnement de la sandbox. La valeur réelle reste sur le poste et
n'est substituée que par le proxy réseau, uniquement vers les destinations
approuvées. Un client qui signe localement le marqueur reste hors périmètre.

## Révocation

`codebox auth remove` révoque l'accès avant de supprimer l'entrée du trousseau : sur les instances Microsandbox en cours d'exécution, la liaison proxy est supprimée à chaud (la sandbox garde un placeholder inerte jusqu'au prochain redémarrage — un avertissement le signale) ; sur les instances arrêtées, la référence persistée est retirée pour le prochain démarrage. La révocation raisonne par **entrée de stockage**, pas par nom de liaison : une `credentialRef` liée à un hôte (par exemple `openai-compatible:openrouter.ai`) alimente la liaison correspondante, et c'est la liaison de la sandbox effectivement alimentée qui est retirée (l'instantané le consigne sous la forme `entrée@magasin#liaison`). Supprimer l'entrée d'un stockage ne touche pas les instances liées à l'autre stockage ; une instance dont la clé venait de l'environnement (par exemple `OPENAI_COMPATIBLE_API_KEY`) est ignorée, cette variable n'appartenant pas à codebox ; une source non confirmable est révoquée puis signalée. Sur agent-vm, la clé est lisible en clair dans la sandbox : la suppression est **refusée** tant qu'une telle instance tourne — y compris lorsque l'entrée supprimée utilise une `credentialRef` spécifique — car retirer la copie du stockage ne révoquerait rien.

## Profils

Un profil nomme un jeu de valeurs pour un même projet : `development`,
`production`, ou ce que le projet utilise. Le périmètre d'import est
**checkout → profil → fichier/composant → variable** : deux profils ayant la
même variable restent distincts, et un même nom de variable dans deux
composants aussi.

Un seul profil est actif à la fois (`codebox secrets profile <nom>`), et il
n'est jamais deviné : `--clear` est refusé tant que des liaisons restent
approuvées, parce que cet état ferait échouer chaque démarrage. `development` et
`production` ne sont jamais combinés implicitement : une liaison enregistrée
pour un autre profil que l'actif est une erreur, pas un repli.

## Limites de protection

Ce que chaque mode garantit, et ce qu'il ne garantit pas.

**Livraison par proxy (défaut).** La valeur ne franchit jamais la frontière :
la sandbox ne détient qu'un marqueur. En revanche, **la sandbox peut utiliser la
valeur** vers les hôtes approuvés — n'importe quel processus de la sandbox, y
compris l'agent, peut appeler ces hôtes et obtenir la substitution. Empêcher la
lecture et autoriser l'usage sont deux choses différentes : approuver une
destination est précisément ce choix.

**Livraison lisible dans la sandbox (`--delivery guest`).** Tout ce qui tourne
dans le sandbox, y compris l'agent, peut lire la valeur, et elle le reste tant
que le sandbox la détient. Un instantané pris pendant qu'elle est livrée la
capture : révoquer ensuite ne nettoie pas cet instantané. Ce mode existe pour
les valeurs qu'une application consomme localement ; pour tout ce qui passe par
le réseau, le mode proxy est le bon.

**Sources conservées.** codebox ne modifie ni ne supprime les fichiers `.env`
d'origine : ils restent sur le poste, et dans l'historique Git s'ils sont
versionnés. Le workspace isolé empêche leur transfert vers la sandbox,
mais rien ne les retire du poste. Les nettoyer relève de l'utilisateur.

**Trousseau.** Les valeurs sont confiées au trousseau natif de la plateforme
(Trousseau, Secret Service, Credential Manager) ; codebox n'ajoute aucun
chiffrement de son côté. Le fichier de repli (`--fallback`) est un fichier JSON
en clair, lisible par le seul propriétaire (`0600`), **non chiffré** : il
demande un consentement explicite et son état est rappelé à chaque affichage.

**Affichage.** Aucune commande codebox n'affiche une valeur : ni la preview
d'import, ni la liste des liaisons, ni `config explain`.
