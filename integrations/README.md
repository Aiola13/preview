# Intégration avec les agents

## Claude Code : `/preview`

[`claude/commands/preview.md`](claude/commands/preview.md) est une commande
personnalisée : elle lance `preview reload` (ou `up`), lit l'erreur en cas
d'échec, corrige et recommence, trois fois au plus.

Installation pour l'utilisateur `dev` (tous les projets) :

    mkdir -p ~/.claude/commands
    cp ~/preview/integrations/claude/commands/preview.md ~/.claude/commands/

Ou pour un seul projet : dans `.claude/commands/` du dépôt.

## Autres agents : `AGENTS.md`

Copier le bloc de [`AGENTS.md`](AGENTS.md) dans le `AGENTS.md` du projet. Il
explique `preview up`, `preview reload` et `preview logs`.

## T3 Code

Dans les réglages du projet, définir `preview up` comme script lancé à la
création d'un worktree. À la suppression du worktree, rien à faire : le daemon
remarque en moins d'une minute que le dossier a disparu et libère le port,
l'adresse et les process (ou lancer `preview down` avant de supprimer).

## Facultatif : recompiler à chaque fin de tour

[`claude/stop-hook.sh`](claude/stop-hook.sh) est un hook « Stop » de Claude
Code. Pour un projet `artifact`, il lance `preview reload` à la fin de chaque
tour et renvoie l'erreur à Claude si la compilation échoue (une seule fois par
tour). La configuration à ajouter est en tête du script. Pour les projets web,
il ne fait rien : le serveur de dev recharge seul.
