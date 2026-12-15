---
description: Relance la preview de ce worktree, la vérifie dans un navigateur, puis corrige les erreurs (3 essais au plus)
allowed-tools: Bash(preview:*), Bash(git status:*), Bash(git diff:*), Read, Edit, Write, Grep, Glob
---

Rends ce worktree testable avec l'outil `preview`, puis donne l'adresse ou les fichiers produits.

1. S'il n'y a pas de `preview.yml` à la racine du worktree :
   - lance `preview init` (ou `preview init --type artifact` pour un projet compilé) ;
   - complète-le d'après le projet (`package.json`, `Cargo.toml`, `go.mod`…) ;
   - pour un projet web, la commande `run` doit écouter sur `127.0.0.1:$PORT`. Pour Vite, autorise le nom de la preview dans `vite.config.*` :
     `server: { allowedHosts: [process.env.PREVIEW_HOST].filter(Boolean) }` ;
   - pour un projet compilé, `image` doit être un nom complet (`docker.io/library/rust:1`).
2. Lance `preview reload --json`. Si la réponse dit qu'aucune preview n'existe pour ce dossier, lance `preview up --json` à la place.
3. Si `ok` vaut `false` : lis `error` et `log_tail`. Si ce n'est pas assez, lance `preview logs -n 200`. Corrige la cause dans le code du projet ou dans `preview.yml`, puis reviens à l'étape 2.
4. Projet compilé : donne les fichiers du dernier build (`preview.builds[0].files`). C'est fini.
5. Projet web : lance `preview check --json` (ajoute `--path /page` pour les pages que tu as modifiées). Il ouvre la page en taille ordinateur et mobile et renvoie `check.pages[]`, chacune avec `errors`, `warnings` et `screenshot`.
   - Ouvre les deux captures (`screenshot`, des fichiers PNG) avec Read et regarde si la page ressemble à ce qui est attendu, sur ordinateur comme sur mobile : rien de cassé, de vide, de coupé ou qui déborde.
   - S'il y a des erreurs (console, exceptions, requêtes en échec, réponses HTTP 400 ou plus) ou un problème visible, corrige-les et reviens à l'étape 2.
   - Sinon, donne l'URL (`preview.url`) et dis en une phrase ce que montrent les captures. C'est fini.

Règles :
- **Trois essais au plus** en tout, reload et check compris. Après le troisième échec, arrête-toi et explique ce qui bloque, avec les lignes de journal utiles.
- Ne contourne pas la vérification : ne change pas `health` vers une page qui répond toujours, n'augmente pas `memory`, `cpu` ou `timeout` sans raison visible dans le journal, et n'ajoute à `check.ignore` que des erreurs qui ne viennent pas du projet (extension, service externe), en le disant.
- Ne lance pas le serveur toi-même, ne tue aucun process et n'utilise pas de port fixe : `preview` s'en occupe (`$PORT`).
- Si `preview` répond que le daemon ne répond pas, ou que Playwright est absent, arrête-toi et dis-le : ce n'est pas au projet de le réparer.

$ARGUMENTS
