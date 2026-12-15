<!-- Bloc à coller dans le AGENTS.md (ou CLAUDE.md) d'un projet. -->

## Tester ses changements : `preview`

Ce projet se teste avec `preview`, qui transforme le worktree courant en adresse web (projet `web`) ou en fichiers téléchargeables (projet `artifact`). Le fichier `preview.yml` à la racine décrit le projet ; s'il manque, crée-le avec `preview init` et complète-le.

- `preview up` : installe (`setup`), lance (`run`) ou compile (`build`), attend que ça marche, puis affiche l'URL ou les fichiers produits. À lancer une fois par worktree.
- `preview reload` : relance le serveur ou recompile après une modification, sans refaire `setup`. Ajoute `--setup` après un changement de dépendances.
- `preview logs` : les dernières lignes du journal ; `preview logs -f` pour le suivre en direct.
- `preview status` : état de la preview de ce dossier.
- `preview check` (projet web) : ouvre la page dans Chromium, en taille ordinateur et mobile, enregistre deux captures et liste les erreurs console, les exceptions et les requêtes en échec. `--path /page` pour une autre page. Lance-le après chaque `reload` réussi, regarde les captures et corrige les erreurs.

Toutes les commandes acceptent `--json`. Erreurs à ignorer (extension, service externe) : `check.ignore` dans `preview.yml`, jamais pour masquer une erreur du projet. En cas d'échec, le code de sortie est non nul et les dernières lignes du journal sont sur stderr : lis-les, corrige, puis relance `preview reload`. Trois essais au plus, ensuite explique ce qui bloque.

À respecter :
- Le serveur écoute sur `127.0.0.1:$PORT`, jamais sur un port fixe. Variables disponibles : `PORT`, `PREVIEW_URL` (adresse complète), `PREVIEW_HOST`, `PREVIEW_ID` (unique par worktree : sers-t'en pour nommer une base de données de test).
- Les serveurs de dev doivent autoriser `PREVIEW_HOST` (Vite : `server.allowedHosts`).
- Ne lance pas le serveur toi-même et ne tue pas de process : passe par `preview`.
