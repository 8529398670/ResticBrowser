# Restic Browser

A web page that shows one file tree for all the snapshots in your restic repos. It only reads: it never makes, changes, prunes or unlocks a backup.

- **Browse**: every path from every snapshot, once. Pick a row to see a dot for each snapshot and, beside the tree, each version to download or preview.
- **Views**: all paths merged, moved files joined, newest of everything, or one point in time. Repos show as a folder each or as one tree.
- **Compare**: what differs between two snapshots, also of two repos.
- **Duplicates**: files that are in the latest snapshots more than once.
- **Repos**: how each repo's scan went, and every snapshot.

## Set up a repo

1. Write the repo's password into a file outside this folder that only you can read:

   ```bash
   mkdir -p ~/.config/restic-passwords && chmod 700 ~/.config/restic-passwords
   ```

   ```bash
   nano ~/.config/restic-passwords/Photos.pass && chmod 600 ~/.config/restic-passwords/Photos.pass
   ```

2. List the repo in `config/config.yaml`. Both paths are absolute, and any mounted drive or folder will do:

   ```yaml
   restic:
     repos:
       - name: Photos
         path: /mnt/backup/photos
         password_file: /home/me/.config/restic-passwords/Photos.pass
         view: merged            # merged, moved, newest or point
         missing_files: grey     # grey or hidden
   ```

3. Start it: `scripts/run.sh` on this computer (needs `restic` on the PATH), or `docker/run.sh` in Docker (the image has its own copy).

In Docker, every repo and password file is mounted read-only. If only the owner of the repo files may read them, set `docker.user` to that owner, such as `"1000:1000"`. If a drive was not connected when the container started, connect it and run `docker/restart.sh`.

## How it works

The first scan of a repo reads its folder listings (not its file contents) into an index at `<app dir>/restic/index/<name>.db`. After that only new snapshots are read, every `restic.refresh_minutes` and at each start. An index can be deleted at any time: the next start builds it again.

Downloads and previews stream from `restic dump`. A download that fails part way is cut off, so the browser reports it as failed.

Files in different repos are matched exactly when they are small. Restic cuts large files up differently in each repo, so those are matched by name, size and date, and shown as "Likely the same".

Only accounts of the first instance can see backups, unless `restic.instances` lists others. View links never can.

## Tests

`scripts/make_test_repos.sh` makes small repos under `.run/test-repos`. Then:

```bash
cargo test -- --include-ignored --skip write_the_reference_files
```
