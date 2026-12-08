# Agent notes

- Push changes straight to master while developing. Do not open pull requests (user, 2026-12-06).
- The running daemon keeps its old binary after an install. Restart it with `wist daemon stop`, which refuses while a turn is running or waiting on a permission (never pass `--force` without asking), and restart the `wist-web` user service after replacing `~/.local/bin/wist-web`.
