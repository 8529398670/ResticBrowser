# Restic Browser

A web page that shows one file tree for all the snapshots in your restic repos. Other computers can also back their folders up to it. It can also copy one repo into another, and merge several into a new one. It only reads a repo until its owner lets it accept backups, or copies or merges others into it, and then it only adds: it never changes or prunes one. You can take snapshots off its list, which deletes no file contents and can be undone. The only files it deletes are a second set of a repo's: the old one after a checked move, or a clone you remove. Repos can be on drives, on Samba shares and in clouds.

- **Browse**: every path from every snapshot, once. Pick a row to see a dot for each snapshot and, beside the tree, each version to download or preview.
- **Views**: all paths merged, moved files joined, newest of everything, or one point in time. Repos show as a folder each or as one tree.
- **Show as**: a tree that opens in place, or a list or icons that show one folder at a time like a file browser. Click a folder to go into it, and use the path above to go back.
- **Compare**: what differs between two snapshots, also of two repos.
- **Duplicates**: files that are in the latest snapshots more than once.
- **Snapshots**: every snapshot of every repo.
- **Repos**: how each repo's scan went. The owner adds and moves repos here.
- **Drives**: what each drive slot holds.
- **Clean up**: snapshots you do not need, taken off a repo's list or put back.
- **Copy**: the snapshots of one repo added to another, and clones of whole repos.
- **Merge**: several repos copied into one new repo, with one folder structure.
- **Servers**: other servers of this app, linked with this one, and the repos each shares.
- **Clients**: other computers that back their folders up here, when asked or every day.
- **Reconstruction maps**: a small daily copy of everything in a repo but the file contents, to repair it with.

## Start it

`scripts/run.sh` on this computer (needs `restic` on the PATH), or `docker/run.sh` in Docker (the image has its own copy).

## Add a repo from a drive

Docker shows the container ten numbered slots. A drive can go in or out of one while the container runs, and one drive can hold many repos.

1. Put the drive in a slot. `lsblk -f` lists the drives:

   ```bash
   docker/slots.sh mount 1 /dev/sdb1 --keep
   ```

   `--keep` adds a line to `/etc/fstab`, so the drive returns to its slot after a restart or when it is plugged in again. A folder works in place of a device, without `--keep`.

2. On the **Repos** screen, choose **Add repo**, pick one of the repos found on the drive, and type its password. The password is tried first and then stored encrypted in the app's database. It never reaches the disk in the clear, and no page or log shows it.

To swap drives:

```bash
docker/slots.sh unmount 1
```

`docker/slots.sh list` shows what is in each slot. A repo that moves to another slot is found again by itself, within half a minute. While its drive is away it can still be browsed, but nothing can be downloaded.

The **Drives** screen shows the same: each slot with the label, model, device and file system of its drive, its folder on the host, its free space and the repos on it. The Repos, Copy, Merge and Clients screens show where each repo is. These paths are shown to admins only. The names come from the host's `/run/udev/data`, which the container gets read-only; without it, only the folders are shown.

The slots are the folders `1` to `10` in `docker.slots_dir` (`~/restic-slots` by default; empty turns them off). Drives are mounted read-only, unless you add `--writable` (see below). New drives reach a running container only on a Linux host. With Docker Desktop or colima, put folders in the slots and run `docker/restart.sh` after a change.

Removing a repo on the Repos screen deletes its saved password and index. Its maps stay, and the repo itself is not touched.

### Drive bays

For a USB enclosure with several bays, list them in `config/config.yaml`: each bay's number and the serial number of the USB bridge built into it (`cat /sys/bus/usb/devices/*/serial` lists them). The Drives screen then has a **Bays** card: each drive's partitions, used and free space, repos, type and speed, and the last drive seen in an empty bay.

```yaml
restic:
  bays:
    - number: 1
      bridge: "0123456789"
```

## Clean up snapshots

The **Clean up** screen takes snapshots off the list of a repo. The repo has to be one added on the Repos screen, on a drive that is mounted writable (`docker/slots.sh mount ... --writable`).

- **Leftovers** are snapshots that another one of the same folders, computer and date has everything of. A backup that was run again for files it could not read leaves one. restic compares the two once more before anything goes.
- **Any other snapshot** can go too. The screen first shows which of its files no other snapshot of the repo has.
- **Put back** works until the repo is pruned with `restic prune`. The app keeps the snapshot's own small file for it.

Nothing is removed while something else is using the repo. No file contents are deleted, so this frees no space: only `restic prune`, which you run yourself, does. An old copy or a clone that still has the snapshot is not changed, and the app then no longer deletes its files.

## Move a repo

On the Repos screen, choose **Move** in the row of a repo, then a writable drive or a remote and the folder it is to be in. It keeps its name, password, index, maps and backups.

1. **Copy.** Every file is compared with its hash as it is read. A damaged one stops the move, and nothing is deleted.
2. **Check.** Every file is read back from the new place. On a remote that is a download of the whole repo. Backups to the repo go on during both steps.
3. **Switch.** New backups are held up for the last look at what came in since. The computers try again by themselves.
4. **Delete.** The old copy goes, unless you choose **Keep the old copy**. Only restic's own files are deleted, and only while the repo has every one of them. Other files in the folder stay.

Within one drive the folder is only renamed. A move goes on after a restart, waits for a drive that was unplugged or a remote that does not answer, and can be stopped. Several can be queued; they run one after the other. Removing a stopped one from the list deletes its unfinished copy.

An old copy on a drive that is mounted read-only cannot be deleted. It stays, and the **Drives** screen lists it as an old copy, with a button to delete it once the drive is writable:

```bash
docker/slots.sh unmount 1
docker/slots.sh mount 1 /dev/sdb1 --writable --keep
```

An old copy is never used in place of the repo, not even while the drive of the repo is away. A repo listed in `config.yaml` is moved by hand.

## Move a folder inside a repo

On the Browse screen, pick a folder and choose **Move…**, then open the folder it is to go into. Change the end of the path to give it another name. **Next** shows what the move would do, and **Move** starts it. The Repos screen shows how far it is.

- The folder moves in every snapshot that has it. A snapshot cannot be changed, so each gets one that takes its place, with the same date, computer and tags. No file contents are read or copied, so size does not matter.
- If there is a folder at the new place, the two become one. If different files would get the same path, nothing is changed and the paths are listed.
- All new snapshots are compared with the old ones, and `restic check` runs, before an old one is taken off the list. The old ones are then on the **Clean up** screen, and can be put back until the repo is pruned.
- An import into the folder goes to its new place from then on. A backup of a linked computer, a daily copy into the repo, or an import into a folder above saves to its own paths, so the old folder is back after its next run. The dialog names them.
- A clone of the repo keeps the old snapshots beside the new ones.
- It works for repos that were added here and are on a drive mounted writable. No backup or import into the repo runs meanwhile. A move goes on after a restart.

## Copy into another repo

A copy adds the snapshots of one repo to another repo, which keeps its own password and all that is in it. On the **Copy** screen, or with **Copy into…** in the row of a repo:

1. Pick the repo to copy and the one it goes into. That one has to be on a remote, or on a drive that is mounted writable, with room for the whole old repo and 5 GB to spare. To copy into a new repo, make it with **New repo** first.
2. Copy all snapshots, or only the ones you pick.

The old repo is only read. Every file is cut again for the other repo, so what it has already is not stored twice. Snapshots keep their date, computer, folders and tags, and have their old ID as `original`. One that is there already is checked and not made again.

- **Copy new** on a finished copy sends the snapshots that were made since. Those you did not pick the first time stay out.
- **Copy what is new every day** runs it each day at a time you choose. With **Both ways** the other repo is copied into this one too, as a second copy, and both end up with every snapshot. A snapshot that is in the other repo already is not copied again, and one you deleted there does not come back.
- A daily copy whose repo is away tries again every 5 minutes and lets other copies go first.
- Progress, checks and damaged files are as for a merge (see below). One copy or merge runs at a time.
- Until a copy is done, neither repo can be removed or moved.

## Clone a repo

A clone is a second repo with the same files and the same password, which restic can use without this app. On the **Copy** screen choose **New clone**, or **Clone to…** in the row of a repo, then a drive or a remote.

- The first run sends everything, reads every file back and has restic check it. Later ones send only what is new, once a day or when you choose **Update now**.
- Nothing is ever removed from a clone, not even what was pruned from the repo.
- A clone waits for a drive or remote that is away, and goes on from there.
- The Repos table shows where each clone is and how old it is.
- **Remove** leaves the files as an old copy, or deletes them. They are only deleted while the repo has every one of them. After a prune it does not, so delete the folder by hand then.

To use a clone when the repo is lost, remove the repo from the app and add the clone with **Add repo**.

## Remotes: Samba shares and clouds

The Remotes screen lists folders that are somewhere else. Import them into a restic repo, or put repos and clones on them. It uses [rclone](https://rclone.org), which is in the image.

- **The server's own rclone config** is found by itself. `docker.rclone_dir` (`~/.config/rclone`) is mounted read-only, and a remote you add to it with `rclone config` shows up within seconds.
- **Add a Samba share** needs the server, the share and a user.
- **Paste an rclone config** takes what `rclone config show` prints on another computer.

What you add in the app is encrypted in the database. rclone gets it through a file that is only in memory. Settings that run a program or read a file on the server are refused, and so are remotes of type `local`.

An import copies a folder of a remote, or of a drive in a slot, into a repo as a snapshot, once or every day. Files go straight into the repo, so it needs no room for a copy. Files with the same size and date as last time are not read again. An import that was cut off goes on, waits for a remote or drive that is away, and lists every file it could not read. Its bar fills once the files are counted, which goes on while the first ones are read.

Google Drive can have several files or folders with the same name in one folder. An import gives all but one a new name in the repo, such as `Essay (2).docx`, and changes nothing on the drive. This can be turned off in its dialog; then only one of them is imported and the others are listed. A file that shares its name, or is in a folder that does, is first copied into the app's data folder, and deleted there as soon as it is opened.

A new import or backup of a linked computer leaves out the usual junk: system files, trash, caches, Android app caches, build output and unfinished downloads. Each group is a checkbox in its dialog. What they skip is in `src/restic/junk.rs`.

A repo that is imported into has to be on a remote, or on a drive that is mounted writable.

### Repos on a remote

**New repo**, **Move** and **Clone to…** offer the remotes beside the drives, and **Add repo** takes a repo that is on one already. Such a repo can do all that others can: browse, download, back up to, map, copy into, and merge into a new repo. A merge writes its new repo to a drive; move or clone it from there.

- The first read, downloads and backups are as slow as the connection. What is needed over and over is kept on the server, in the data folder.
- What a computer backs up is held in the data folder until it is whole and has the right hash, and is sent on then. That needs 1 GB free there.
- The remotes are asked every minute whether their repos are there, and less often while they do not answer. Until then a repo shows as not connected, and can still be browsed.

## Jobs on the server

Long restic jobs can run on the server beside this app, with the job runner in [companion/](companion/README.md). Set `docker.restic_jobs_dir` to its `jobs` folder and run `docker/run.sh`. The owner then gets a **Jobs** screen under Storage: what is running, how far it is and when it will be done, the finished jobs, and how much room each repo takes. It is view only, and the app gets the folder read-only.

`companion/` also has the command that mounts drives by bay number.

## Link servers

Two or more servers of this app, on one network or anywhere, can use each other's repos. Each keeps its own repos and passwords, and nothing is shared until you say so.

1. On one server, open **Servers** and press **Make a code**. It works once, for 15 minutes.
2. On the other server, press **Use a code** and paste it. **Find servers** lists those on the local network, but linking always needs the code.
3. On each server, press **Share repos** and choose what the other may do with each repo: **Read**, or **Read and add**.
4. On the other server, **Add to Repos** puts a shared repo beside your own. Browse it, or copy, merge and clone it. To keep two repos in sync, make a daily copy between them (see above).

**How they reach each other.** Servers try the local network first, then Tailscale, then the public address (`server.public_url`, which has to be HTTPS). They look for a better way every few minutes, and the screen shows which one is in use. If only one of the two can reach the other, use the shared repos from that one.

The first two need the link port, which is closed until you set it in `config.yaml` on at least one of the two:

```yaml
docker:
  link_address: 0.0.0.0
  link_port: 32653
```

Then run `docker/run.sh` again. The port has TLS with its own certificate, which the code carries, so another computer cannot pose as the server. It serves linked servers only: not the web app, and no logins. Two servers on one computer need different ports; **Find servers** looks at 32653, 32654 and 32655. Docker opens the port past `ufw`; without Docker, a firewall has to allow it.

**What a linked server can do.** It reads the repos you share, and adds snapshots to those shared with **Read and add**. It can never change or delete anything in them. It does get the password of each shared repo, so ending a share or a link stops its access here, but does not take back the password or what it copied. A repo of a linked server cannot be shared on, moved, or backed up to from here.

Over a public address behind Cloudflare, one file can be at most 100 MB on the free plan. The files of a restic repo are normally smaller.

## Or list a repo in config.yaml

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

3. Start it again.

In Docker, every repo and password file is mounted read-only. If only the owner of the repo files may read them, set `docker.user` to that owner, such as `"1000:1000"`. The container does not start while a drive listed here is missing.

## Back up other computers

A small program on each computer runs restic there. It cuts and encrypts the files on that computer and sends only what the repo does not have yet. Source files are only read.

1. New repos need a drive that can be written to. A folder of a drive that is mounted already works too:

   ```bash
   docker/slots.sh mount 2 /mnt/storage/restic --writable --keep
   ```

   The user in `docker.user` must be allowed to write to it. ext4 is a safer choice than exFAT, which handles a cable pulled out in the middle of a write poorly.

2. On the **Clients** screen, choose **Add a computer** and paste the command in a terminal on that computer: a Mac, Linux or Windows. It works once, for 15 minutes, needs no administrator, and starts the program whenever you sign in.

3. Choose **New backup** on that computer's card. Pick a folder, and every day or only when asked. A backup that was missed, because the computer slept or its drive was away, runs as soon as it can.

By default each computer gets a repo of its own. Its password is shown once: save it. Backups can also go to a shared repo, which stores what its computers have in common once, but every computer that uses it can read all of it. A repo that exists already can be shared too: turn on **Accept backups** for it on the Repos screen, if its drive is writable.

**Connection.** Computers connect to the server over HTTPS and nothing connects to them. With **Connection** you can pick a host from the computer's own `~/.ssh/config` instead. It then goes through SSH, and back to HTTPS whenever that does not work.

**On the computer**, the program is in `~/Library/Application Support/restic-client` (Mac), `~/.local/share/restic-client` (Linux) or `%LOCALAPPDATA%\restic-client` (Windows). `restic-client status`, `run`, `ssh` and `uninstall` are there for the terminal. macOS asks for permission the first time it reads a removable drive or a folder such as Documents.

**What it cannot do.** A computer can only add to the repos its backups use. It cannot delete or replace anything in them, and **Unlink** ends its access at once. It does get the repo's password for each run, so it could read a copy of the repo it had some other way. No old snapshots are removed by themselves, so repos only grow.

Without Docker, `scripts/build_client.sh` builds the program that the server hands out.

## Merge repos

The **Merge** screen makes a new repo and copies the snapshots of others into it. The old repos are only read. Every file is read out of its old repo and cut again for the new one, so what the repos have in common is stored once.

1. The new repo needs a drive that can be written to (`docker/slots.sh mount ... --writable`, as above), with room for the old repos together and 5 GB to spare. It can be the drive the old repos are on.
2. On the **Merge** screen, pick the repos and how their folders are laid out. The page shows a preview.

   | Layout | `/F/Dropbox/School/notes.txt` in the repo School becomes |
   |---|---|
   | Clean volumes | `/School/notes.txt` |
   | Volumes with full old paths | `/School/F/Dropbox/School/notes.txt` |
   | One blended tree | `/F/Dropbox/School/notes.txt` |

   A volume can have another name, or be inside a folder: `Dropbox/School`.
3. Name the new repo and start. Its password is shown once: save it.

The new repo gets every old snapshot, with its date, computer and tags, and its old ID as `original`. One more, tagged `combined`, holds the newest state of everything. In a blended tree the newer of two files with one path is in it; the old snapshots stay whole.

- **Progress.** The page can be closed. A merge that is stopped, or cut off by a restart, goes on from about where it was: it repeats at most about 25 GB. If a drive is unplugged it waits for it.
- **Checks.** The names, sizes, dates and rights of all files are compared with the old repo, and `restic check` runs over the new one. With **Read every file back**, which is on unless you turn it off, the contents of every file are read from the new repo and compared too.
- **Damaged files.** If a file cannot be read from an old repo, the merge stops and lists it. Try again, or go on without exactly the files listed.
- **More repos** can be added to a merge that is done. That makes one more combined snapshot.

One merge or copy runs at a time. Until it is done, the new repo accepts no backups and none of its repos can be removed from the app. The old repos are never deleted: do that yourself, once you are happy with the new one.

## Reconstruction maps

A map is a copy of a repo's config, keys, snapshots and index, and of the packs that hold folder listings. That is the file tree, the ordered chunk hashes of every file, and where each chunk is. If those parts of a repo are damaged, its file contents can survive and still be nearly impossible to put back together. A map puts them back. It cannot bring back file contents that are lost.

A map is made of restic's own files, unchanged, so it stays encrypted and needs the repo's password.

- Each connected repo gets one every `restic.map_interval_hours` (24; 0 turns it off) if it has changed. The newest `restic.maps_keep` (7) are kept in `<app dir>/restic/maps`. Files that did not change are shared between them and take no extra room.
- Every file is checked against its hash as it is copied. If the repo has a damaged one, no map is made, the older maps stay, and the Repos screen says so.
- **Make map now** and **Download map** are on the Repos screen. Keep a copy somewhere other than the drive with the repo.

The program makes and checks one by itself too, without a server or a config:

```bash
restic-browser map create --repo /mnt/backup/photos --password-file photos.pass --out photos.map.tar
```

```bash
restic-browser map check --map photos.map.tar --password-file photos.pass
```

In Docker, that is `docker exec restic-browser /app/server map ...`, writing below `/app/data`.

restic can open an unpacked map as a repo, so `restic snapshots`, `restic ls` and `restic find` work on it.

### Repair a repo with a map

Work on a copy of the repo, never on the only one. This app never changes the files of a repo in place, so these steps are by hand.

1. Unpack the map:

   ```bash
   mkdir map && tar -xf photos.map.tar -C map
   ```

2. Put back what is missing or damaged in the copy:

   ```bash
   rsync -a --checksum map/ repo-copy/
   ```

3. If the repo was pruned or backed up to after the map was made, bring the index up to date with the packs that are there:

   ```bash
   restic -r repo-copy repair index
   ```

4. Check it, the file contents included:

   ```bash
   restic -r repo-copy check --read-data
   ```

The idea is close to [restic pull request 3235](https://github.com/restic/restic/pull/3235), which keeps everything but the file contents in a second "hot" repo. It was closed without being merged, and its author built it into [rustic](https://github.com/rustic-rs/rustic) instead.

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
