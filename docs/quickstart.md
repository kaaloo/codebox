# Guide de démarrage

Pour un premier lancement, exporte la clé API de ta plateforme compatible OpenAI dans ton terminal. Si tu comptes tester la preview HTTP du prompt 3 sur Microsandbox, configure d'abord le port avant de créer le sandbox avec `codebox ports add 3000` (aucun port de preview n'est publié par défaut et les correspondances de ports ne s'appliquent qu'à la création).

macOS / Linux :

```bash
export OPENAI_COMPATIBLE_API_KEY="ta-clé"
codebox
```

Windows (PowerShell) :

```powershell
$env:OPENAI_COMPATIBLE_API_KEY = "ta-clé"
codebox
```

`codebox` sans argument utilise **Microsandbox en isolation `full`** : l'agent, sa TUI et ses identifiants tournent dans la microVM, dont le workspace est isolé (aucun fichier du poste n'y est monté). `agent-vm` reste disponible explicitement via `--runtime agent-vm` ou `CODEBOX_RUNTIME`.

La commande prépare le workspace de la sandbox, démarre l'agent et attache la TUI OpenCode native.

Pour rendre la clé persistante et enregistrer le runtime, le workspace ou d'autres réglages, consulte la page [Configuration](config.md).

Le premier démarrage d'un sandbox Microsandbox installe ~384 Mio de paquets dans la microVM et peut dépasser largement une minute ; les démarrages suivants sont rapides.

## Prompts d'exemple

Une fois attaché, ces prompts exercent les dimensions clés de l'expérience :

1. **« Qu'y a-t-il dans ce workspace ? Décris la structure du projet. »** — inférence et outils fichiers de base.
2. **« Sur quel OS, noyau et architecture tournes-tu ? »** — confirme que l'agent s'exécute dans le sandbox Linux, pas directement sur ton Mac.
3. **« Code un petit jeu snake servi par un serveur Node sur le port 3000, puis lance-le. »** — écriture de fichiers + serveur de dev ; si `codebox ports add 3000` a été exécuté avant la création du sandbox, ouvre `http://localhost:3000` pour vérifier la preview. Si le sandbox existait déjà, exporte d'abord le travail généré (`codebox workspace export` puis `git apply`), exécute `codebox ports add 3000` puis `codebox recreate --runtime microsandbox` (la recréation supprime les fichiers et sessions propres à la sandbox), et relance le serveur.
4. **« Écris un script python qui affiche la suite de Fibonacci et exécute-le. »** — toolchain polyglotte dans le sandbox.
5. **« Modifie un fichier, puis annule ta modification. »** — outils d'édition et revue de diff.
6. **Détache-toi (Ctrl+C / quitte), conserve le runtime, puis relance `codebox --runtime microsandbox` ou `codebox --runtime agent-vm`** — continuité de session et reconnexion.
7. **« Envoie les logs de ton serveur de dev dans /tmp/server.log et montre-moi les dernières lignes. »** — comportement du scratch space hors du répertoire projet.

## Aller plus loin

- [Utilisation](usage.md) : commandes, instances par projet, niveaux d'isolation.
- [Configuration](config.md) : assistant `setup`, variables d'environnement, skills, MCP.
- [Identifiants et secrets](credentials.md) : trousseau et protection par runtime.
